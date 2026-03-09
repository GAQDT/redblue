// cmd/webui — RedBlue-Go interactive web UI.
//
// Usage:
//
//	go run ./cmd/webui [--addr :8080]
//
// Serves a single-page benchmark UI at GET / and runs benchmarks via POST /api/run.
package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"math"
	"math/rand"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"redblue-go/internal/core"
	"redblue-go/internal/scenarios"
)

//go:embed web
var webFS embed.FS

// ── Request / Response ────────────────────────────────────────────────────────

type RunRequest struct {
	Scenario     string  `json:"scenario"` // "bank" | "tpcw"
	Sites        int     `json:"sites"`
	Ops          int     `json:"ops"`
	Seed         int64   `json:"seed"`          // 0 = random
	WithdrawProb float64 `json:"withdraw_prob"` // bank
	DepositProb  float64 `json:"deposit_prob"`  // bank
	Rate         float64 `json:"rate"`          // bank interest rate
	BuyProb      float64 `json:"buy_prob"`      // tpcw
	Threshold    float64 `json:"threshold"`     // tpcw stock threshold
	Restock      float64 `json:"restock"`       // tpcw restock qty
}

// SiteLatency holds per-site average latency for RED and BLUE ops (milliseconds).
type SiteLatency struct {
	RedAvgMs  float64 `json:"red_avg_ms"`
	BlueAvgMs float64 `json:"blue_avg_ms"`
	RedCount  int     `json:"red_count"`
	BlueCount int     `json:"blue_count"`
}

// latAccum accumulates latency samples for one (site, color) bucket.
type latAccum struct {
	sum   float64
	count int
}

func (a *latAccum) add(ms float64) { a.sum += ms; a.count++ }
func (a *latAccum) avg() float64 {
	if a.count == 0 {
		return 0
	}
	return a.sum / float64(a.count)
}

type BenchResult struct {
	Scenario   string                 `json:"scenario"`
	Sites      int                    `json:"sites"`
	Total      int                    `json:"total"`
	Red        int                    `json:"red"`
	Blue       int                    `json:"blue"`
	ElapsedMs  int64                  `json:"elapsed_ms"`
	Throughput float64                `json:"throughput"`
	States     map[string]string      `json:"states"`
	Consistent bool                   `json:"consistent"`
	Latencies  map[string]SiteLatency `json:"latencies"`
	SiteOrder  []string               `json:"site_order"`
	Error      string                 `json:"error,omitempty"`
}

type PaperRequest struct {
	Seed         int64 `json:"seed"`           // 0 = random
	Quick        bool  `json:"quick"`          // faster debug mode
	OpsPerWorker int   `json:"ops_per_worker"` // 0 = default
}

type CurvePoint struct {
	Outstanding int     `json:"outstanding"`
	Throughput  float64 `json:"throughput"`
	LatencyMs   float64 `json:"latency_ms"`
	RedRatio    float64 `json:"red_ratio,omitempty"`
	BlueRatio   float64 `json:"blue_ratio,omitempty"`
}

type CurveLine struct {
	Label  string       `json:"label"`
	Sites  int          `json:"sites,omitempty"`
	Points []CurvePoint `json:"points"`
}

type FigureCurve struct {
	Figure  string      `json:"figure"`
	Title   string      `json:"title"`
	Caption string      `json:"caption"`
	Lines   []CurveLine `json:"lines"`
}

type PaperResult struct {
	Fig9  FigureCurve `json:"fig9"`
	Fig11 FigureCurve `json:"fig11"`
	Fig12 FigureCurve `json:"fig12"`
	Notes []string    `json:"notes"`
	Error string      `json:"error,omitempty"`
}

type trialStat struct {
	Throughput float64
	LatencyMs  float64
	RedRatio   float64
	BlueRatio  float64
}

// Paper8cdResult holds per-site-count latency samples for Singapore users,
// used to draw Figure 8c (BLUE CDF) and Figure 8d (RED CDF).
type Paper8cdResult struct {
	BlueSamples map[string][]float64 `json:"blue_samples"` // "2-site" -> []float64
	RedSamples  map[string][]float64 `json:"red_samples"`
	Error       string               `json:"error,omitempty"`
}

// siteGeoNames maps site index (0-based) to geographic names per Table 3 ordering.
var siteGeoNames = []string{"US-East", "US-West", "Ireland", "Brazil", "Singapore"}

// benchSiteRTT is the round-trip time (ms) between each pair of sites,
// taken directly from Table 3 of Li et al., OSDI'12.
var benchSiteRTT = [5][5]float64{
	{0, 80, 87, 118, 253},
	{80, 0, 149, 173, 168},
	{87, 149, 0, 176, 229},
	{118, 173, 176, 0, 352},
	{253, 168, 229, 352, 0},
}

// nearestReplicaFor returns the replica index and one-way RTT (ms) from a client
// at clientLoc to its nearest replica in a cluster of numReplicas nodes.
// If clientLoc < numReplicas the client is co-located with a replica (RTT = 0).
func nearestReplicaFor(clientLoc, numReplicas int) (replicaIdx int, oneWayRTT float64) {
	if clientLoc < numReplicas {
		return clientLoc, 0
	}
	best, bestRTT := 0, benchSiteRTT[clientLoc][0]
	for j := 1; j < numReplicas && j < 5; j++ {
		if benchSiteRTT[clientLoc][j] < bestRTT {
			bestRTT = benchSiteRTT[clientLoc][j]
			best = j
		}
	}
	return best, bestRTT
}

// replicaLatencyMs returns the replica-side latency (ms) for one operation
// at replicaIdx in a cluster of numReplicas nodes (Table 3 RTTs).
//   - BLUE: 5ms (local commit; async replication off the client critical path)
//   - RED:  10ms processing + max RTT from this replica to any peer
func replicaLatencyMs(replicaIdx, numReplicas int, isRed bool) float64 {
	if !isRed {
		return 5.0
	}
	var maxRTT float64
	for j := 0; j < numReplicas && j < 5; j++ {
		if j != replicaIdx && replicaIdx < 5 {
			if benchSiteRTT[replicaIdx][j] > maxRTT {
				maxRTT = benchSiteRTT[replicaIdx][j]
			}
		}
	}
	return 10.0 + maxRTT
}

const (
	userToSiteDistanceKm = 80.0
	redCoordRounds       = 2.0 // flush + apply

	blueProcMs = 3.0
	redProcMs  = 8.0

	bankMsgBlueBytes     = 128.0
	bankMsgRedBytes      = 256.0
	tpcwReadMsgBlueBytes = 96.0
	tpcwBuyMsgBlueBytes  = 160.0
	tpcwBuyMsgRedBytes   = 320.0
)

// runMu serialises benchmark runs so their node clusters don't conflict.
var runMu sync.Mutex

// ── Port allocation ───────────────────────────────────────────────────────────

// findFreePorts returns n distinct free loopback ports by binding to :0.
func findFreePorts(n int) ([]int, error) {
	listeners := make([]net.Listener, n)
	ports := make([]int, n)
	for i := 0; i < n; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			for j := 0; j < i; j++ {
				listeners[j].Close()
			}
			return nil, err
		}
		listeners[i] = ln
		ports[i] = ln.Addr().(*net.TCPAddr).Port
	}
	for _, ln := range listeners {
		ln.Close()
	}
	return ports, nil
}

// ── Cluster helpers ───────────────────────────────────────────────────────────

func makeCluster(ports []int) ([]*core.ReplicaNode, error) {
	n := len(ports)
	nodes := make([]*core.ReplicaNode, n)
	for i := 0; i < n; i++ {
		nodes[i] = core.NewReplicaNode(siteGeoNames[i], "127.0.0.1", ports[i])
	}
	allIDs := make([]string, n)
	for i, node := range nodes {
		allIDs[i] = node.ID
	}
	for i := 0; i < n; i++ {
		peers := make([]core.PeerAddr, 0, n-1)
		for j := 0; j < n; j++ {
			if j != i {
				peers = append(peers, core.PeerAddr{
					ID:   siteGeoNames[j],
					Host: "127.0.0.1",
					Port: ports[j],
				})
			}
		}
		nodes[i].Peers = peers
		nodes[i].InitVC(allIDs)
	}
	// nodes[0] (US-East) is the primary; all others route red ops through it.
	if n > 1 {
		primary := core.PeerAddr{ID: siteGeoNames[0], Host: "127.0.0.1", Port: ports[0]}
		for i := 1; i < n; i++ {
			nodes[i].SetPrimary(primary)
		}
	}
	for i, node := range nodes {
		if err := node.Start(); err != nil {
			for k := 0; k < i; k++ {
				nodes[k].Stop()
			}
			return nil, fmt.Errorf("start %s: %w", node.ID, err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	return nodes, nil
}

func stopAll(nodes []*core.ReplicaNode) {
	for _, n := range nodes {
		n.Stop()
	}
}

func fmtState(state map[string]interface{}) string {
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(state))
	for _, k := range keys {
		v := state[k]
		if f, ok := v.(float64); ok {
			parts = append(parts, fmt.Sprintf("%s:%.2f", k, f))
		} else {
			parts = append(parts, fmt.Sprintf("%s:%v", k, v))
		}
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func statesApproxEqual(a, b map[string]interface{}) bool {
	if len(a) != len(b) {
		return false
	}
	const relTol = 1e-9
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			return false
		}
		af, aIsFloat := av.(float64)
		bf, bIsFloat := bv.(float64)
		if aIsFloat && bIsFloat {
			diff := af - bf
			if diff < 0 {
				diff = -diff
			}
			mag := af
			if mag < 0 {
				mag = -mag
			}
			if mag < 1 {
				mag = 1
			}
			if diff/mag > relTol {
				return false
			}
		} else if fmt.Sprintf("%v", av) != fmt.Sprintf("%v", bv) {
			return false
		}
	}
	return true
}

func allConsistent(nodes []*core.ReplicaNode) bool {
	first := nodes[0].GetState()
	for _, n := range nodes[1:] {
		if !statesApproxEqual(first, n.GetState()) {
			return false
		}
	}
	return true
}

func collectStates(nodes []*core.ReplicaNode) map[string]string {
	m := make(map[string]string, len(nodes))
	for _, n := range nodes {
		m[n.ID] = fmtState(n.GetState())
	}
	return m
}

// ── Bank runner ───────────────────────────────────────────────────────────────

func runBank(req RunRequest) BenchResult {
	ports, err := findFreePorts(req.Sites)
	if err != nil {
		return BenchResult{Error: "port allocation: " + err.Error()}
	}
	nodes, err := makeCluster(ports)
	if err != nil {
		return BenchResult{Error: "cluster start: " + err.Error()}
	}
	defer stopAll(nodes)

	rate := req.Rate
	if rate <= 0 {
		rate = 0.05
	}
	sc := scenarios.NewBankScenario(nodes, rate)
	rng := rand.New(rand.NewSource(req.Seed))

	const numClientLocs = 5
	total, red, blue := 0, 0, 0
	redLat := make([]latAccum, numClientLocs)
	blueLat := make([]latAccum, numClientLocs)
	start := time.Now()

	for i := 0; i < req.Ops; i++ {
		clientLoc := i % numClientLocs
		replicaIdx, oneWayRTT := nearestReplicaFor(clientLoc, req.Sites)
		clientRTT := 2 * oneWayRTT
		r := rng.Float64()
		if r < req.WithdrawProb {
			amount := float64(rng.Intn(50) + 1)
			simMs := clientRTT + replicaLatencyMs(replicaIdx, req.Sites, true)
			t0 := time.Now()
			color := sc.Withdraw(replicaIdx, amount)
			ms := float64(time.Since(t0).Microseconds())/1000.0 + simMs
			if color == core.Red {
				red++
				redLat[clientLoc].add(ms)
			} else {
				blue++
				blueLat[clientLoc].add(ms)
			}
		} else if r < req.WithdrawProb+req.DepositProb {
			amount := float64(rng.Intn(100) + 1)
			simMs := clientRTT + replicaLatencyMs(replicaIdx, req.Sites, false)
			t0 := time.Now()
			sc.Deposit(replicaIdx, amount)
			blueLat[clientLoc].add(float64(time.Since(t0).Microseconds())/1000.0 + simMs)
			blue++
		} else {
			simMs := clientRTT + replicaLatencyMs(replicaIdx, req.Sites, false)
			t0 := time.Now()
			sc.AccrueInterest(replicaIdx)
			blueLat[clientLoc].add(float64(time.Since(t0).Microseconds())/1000.0 + simMs)
			blue++
		}
		total++
	}
	for _, n := range nodes {
		n.FlushBlues()
	}
	elapsed := time.Since(start)

	latencies := make(map[string]SiteLatency, numClientLocs)
	for i := 0; i < numClientLocs; i++ {
		name := siteGeoNames[i]
		latencies[name] = SiteLatency{
			RedAvgMs:  redLat[i].avg(),
			BlueAvgMs: blueLat[i].avg(),
			RedCount:  redLat[i].count,
			BlueCount: blueLat[i].count,
		}
	}

	return BenchResult{
		Scenario:   "bank",
		Sites:      req.Sites,
		Total:      total,
		Red:        red,
		Blue:       blue,
		ElapsedMs:  elapsed.Milliseconds(),
		Throughput: float64(total) / elapsed.Seconds(),
		States:     collectStates(nodes),
		Consistent: allConsistent(nodes),
		Latencies:  latencies,
		SiteOrder:  siteGeoNames[:],
	}
}

// ── TPC-W runner ──────────────────────────────────────────────────────────────

func runTpcw(req RunRequest) BenchResult {
	ports, err := findFreePorts(req.Sites)
	if err != nil {
		return BenchResult{Error: "port allocation: " + err.Error()}
	}
	nodes, err := makeCluster(ports)
	if err != nil {
		return BenchResult{Error: "cluster start: " + err.Error()}
	}
	defer stopAll(nodes)

	threshold := req.Threshold
	if threshold <= 0 {
		threshold = 10
	}
	restock := req.Restock
	if restock <= 0 {
		restock = 21
	}
	sc := scenarios.NewTpcwScenario(nodes, threshold, restock)
	rng := rand.New(rand.NewSource(req.Seed))

	const numClientLocs = 5
	total, red, blue := 0, 0, 0
	redLat := make([]latAccum, numClientLocs)
	blueLat := make([]latAccum, numClientLocs)
	start := time.Now()

	for i := 0; i < req.Ops; i++ {
		clientLoc := i % numClientLocs
		replicaIdx, oneWayRTT := nearestReplicaFor(clientLoc, req.Sites)
		clientRTT := 2 * oneWayRTT
		if rng.Float64() < req.BuyProb {
			simMs := clientRTT + replicaLatencyMs(replicaIdx, req.Sites, true)
			t0 := time.Now()
			color := sc.DoBuyConfirm(replicaIdx)
			ms := float64(time.Since(t0).Microseconds())/1000.0 + simMs
			if color == core.Red {
				red++
				redLat[clientLoc].add(ms)
			} else {
				blue++
				blueLat[clientLoc].add(ms)
			}
		} else {
			qty := float64(rng.Intn(5) + 1)
			simMs := clientRTT + replicaLatencyMs(replicaIdx, req.Sites, false)
			t0 := time.Now()
			sc.DoCart(replicaIdx, qty)
			blueLat[clientLoc].add(float64(time.Since(t0).Microseconds())/1000.0 + simMs)
			blue++
		}
		total++
	}
	for _, n := range nodes {
		n.FlushBlues()
	}
	elapsed := time.Since(start)

	latencies := make(map[string]SiteLatency, numClientLocs)
	for i := 0; i < numClientLocs; i++ {
		name := siteGeoNames[i]
		latencies[name] = SiteLatency{
			RedAvgMs:  redLat[i].avg(),
			BlueAvgMs: blueLat[i].avg(),
			RedCount:  redLat[i].count,
			BlueCount: blueLat[i].count,
		}
	}

	return BenchResult{
		Scenario:   "tpcw",
		Sites:      req.Sites,
		Total:      total,
		Red:        red,
		Blue:       blue,
		ElapsedMs:  elapsed.Milliseconds(),
		Throughput: float64(total) / elapsed.Seconds(),
		States:     collectStates(nodes),
		Consistent: allConsistent(nodes),
		Latencies:  latencies,
		SiteOrder:  siteGeoNames[:],
	}
}

func runBankTrialFigure9(seed int64, outstanding int, blueProb float64, opsPerWorker int) (trialStat, error) {
	const sites = 2

	// Enable network simulation for paper benchmarks
	prevEnabled := core.NetworkSimulationEnabled
	core.SetNetworkSimulation(true)
	defer core.SetNetworkSimulation(prevEnabled)

	ports, err := findFreePorts(sites)
	if err != nil {
		return trialStat{}, fmt.Errorf("port allocation: %w", err)
	}
	nodes, err := makeCluster(ports)
	if err != nil {
		return trialStat{}, fmt.Errorf("cluster start: %w", err)
	}
	defer stopAll(nodes)

	sc := scenarios.NewBankScenario(nodes, 0.05)

	workers := sites * outstanding
	if workers < 1 {
		workers = 1
	}
	blueWorkers := int(math.Round(float64(workers) * blueProb))
	if blueWorkers < 0 {
		blueWorkers = 0
	}
	if blueWorkers > workers {
		blueWorkers = workers
	}
	var total int64
	var red int64
	var blue int64
	var totalLatencyNs int64
	var wg sync.WaitGroup

	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			site := workerID % sites
			rng := rand.New(rand.NewSource(seed + int64(workerID)*7919))
			isBlueUser := workerID < blueWorkers
			for i := 0; i < opsPerWorker; i++ {
				// Simulate end-to-end operation latency
				isRed := !isBlueUser
				latencyMs := core.GetOperationLatencyMs(isRed, outstanding, sites)
				if latencyMs > 0 {
					time.Sleep(time.Duration(latencyMs * float64(time.Millisecond)))
				}

				t0 := time.Now()
				if isBlueUser {
					sc.Deposit(site, float64(rng.Intn(10)+1))
					atomic.AddInt64(&blue, 1)
				} else {
					color := sc.Withdraw(site, 0) // qty=0 keeps this path always RED.
					if color == core.Red {
						atomic.AddInt64(&red, 1)
					} else {
						atomic.AddInt64(&blue, 1)
					}
				}
				atomic.AddInt64(&total, 1)
				atomic.AddInt64(&totalLatencyNs, time.Since(t0).Nanoseconds() + int64(latencyMs*1e6))
			}
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(start)
	for _, n := range nodes {
		n.FlushBlues()
	}

	if total == 0 || elapsed <= 0 {
		return trialStat{}, fmt.Errorf("empty trial")
	}
	return trialStat{
		Throughput: float64(total) / elapsed.Seconds(),
		LatencyMs:  float64(totalLatencyNs) / float64(total) / 1e6,
		RedRatio:   float64(red) / float64(total),
		BlueRatio:  float64(blue) / float64(total),
	}, nil
}

func runTpcwTrial(seed int64, sites, outstanding int, buyProb, threshold, restock float64, opsPerWorker int) (trialStat, error) {
	// Enable network simulation for paper benchmarks
	prevEnabled := core.NetworkSimulationEnabled
	core.SetNetworkSimulation(true)
	defer core.SetNetworkSimulation(prevEnabled)

	ports, err := findFreePorts(sites)
	if err != nil {
		return trialStat{}, fmt.Errorf("port allocation: %w", err)
	}
	nodes, err := makeCluster(ports)
	if err != nil {
		return trialStat{}, fmt.Errorf("cluster start: %w", err)
	}
	defer stopAll(nodes)

	sc := scenarios.NewTpcwScenario(nodes, threshold, restock)

	workers := sites * outstanding
	if workers < 1 {
		workers = 1
	}
	var total int64
	var red int64
	var blue int64
	var totalLatencyNs int64
	var wg sync.WaitGroup

	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			site := workerID % sites
			rng := rand.New(rand.NewSource(seed + int64(workerID)*6151))
			for i := 0; i < opsPerWorker; i++ {
				// Determine if this will be a red operation first
				isBuy := rng.Float64() < buyProb
				isRed := false
				if isBuy {
					isRed = true
				}

				// Simulate end-to-end operation latency
				latencyMs := core.GetOperationLatencyMs(isRed, outstanding, sites)
				if latencyMs > 0 {
					time.Sleep(time.Duration(latencyMs * float64(time.Millisecond)))
				}

				t0 := time.Now()
				if isBuy {
					qty := float64(rng.Intn(5) + 1)
					color := sc.DoBuyConfirmWithQty(site, qty)
					if color == core.Red {
						atomic.AddInt64(&red, 1)
					} else {
						atomic.AddInt64(&blue, 1)
					}
				} else {
					sc.ReadOnly(site)
					atomic.AddInt64(&blue, 1)
				}
				atomic.AddInt64(&total, 1)
				atomic.AddInt64(&totalLatencyNs, time.Since(t0).Nanoseconds() + int64(latencyMs*1e6))
			}
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(start)
	for _, n := range nodes {
		n.FlushBlues()
	}

	if total == 0 || elapsed <= 0 {
		return trialStat{}, fmt.Errorf("empty trial")
	}
	return trialStat{
		Throughput: float64(total) / elapsed.Seconds(),
		LatencyMs:  float64(totalLatencyNs) / float64(total) / 1e6,
		RedRatio:   float64(red) / float64(total),
		BlueRatio:  float64(blue) / float64(total),
	}, nil
}

func buildPaperResult(req PaperRequest) PaperResult {
	seed := req.Seed
	opsPerWorker := req.OpsPerWorker
	if opsPerWorker <= 0 {
		if req.Quick {
			opsPerWorker = 8
		} else {
			opsPerWorker = 16
		}
	}
	outstandingLevels := []int{1, 2, 4, 6, 8}
	if req.Quick {
		outstandingLevels = []int{2, 4}
	}
	log.Printf("[paper] start seed=%d quick=%v ops_per_worker=%d levels=%v",
		seed, req.Quick, opsPerWorker, outstandingLevels)
	res := PaperResult{
		Fig9: FigureCurve{
			Figure:  "Figure 9",
			Title:   "2-site throughput vs latency with red/blue workload mixes",
			Caption: "fixed 2-site; x-axis load driven by outstanding requests per user; compares 100% BLUE / 70-30 mix / 100% RED.",
		},
		Fig11: FigureCurve{
			Figure:  "Figure 11 (TPC-W only)",
			Title:   "TPC-W shopping mix throughput vs latency as sites increase",
			Caption: "TPC-W shopping mix (buy=20%); compares 2-site to 5-site curves. RUBiS bidding subplot not included.",
		},
		Fig12: FigureCurve{
			Figure:  "Figure 12",
			Title:   "2-site TPC-W throughput vs latency under workload mixes",
			Caption: "fixed 2-site; compares browsing (5% buy) / shopping (20% buy) / ordering (50% buy).",
		},
		Notes: []string{
			"Each curve point corresponds to one outstanding-requests level, matching the paper's load methodology.",
			"Sites mapped to US-East / US-West / Ireland / Brazil / Singapore; RTTs from paper Table 3.",
		},
	}

	// Figure 9
	fig9Mixes := []struct {
		label    string
		blueProb float64
	}{
		{label: "100Blue/0Red", blueProb: 1.0},
		{label: "70Blue/30Red", blueProb: 0.7},
		{label: "0Blue/100Red", blueProb: 0.0},
	}
	for i, mix := range fig9Mixes {
		log.Printf("[paper] figure9 line=%q start", mix.label)
		line := CurveLine{Label: mix.label, Sites: 2}
		for j, k := range outstandingLevels {
			t0 := time.Now()
			s, err := runBankTrialFigure9(seed+int64(10000*i+100*j), k, mix.blueProb, opsPerWorker)
			if err != nil {
				return PaperResult{Error: "figure9: " + err.Error()}
			}
			log.Printf("[paper] figure9 line=%q outstanding=%d done in %v tput=%.1f lat=%.3f",
				mix.label, k, time.Since(t0).Round(time.Millisecond), s.Throughput, s.LatencyMs)
			line.Points = append(line.Points, CurvePoint{
				Outstanding: k,
				Throughput:  s.Throughput,
				LatencyMs:   s.LatencyMs,
				RedRatio:    s.RedRatio,
				BlueRatio:   s.BlueRatio,
			})
		}
		res.Fig9.Lines = append(res.Fig9.Lines, line)
	}

	// Figure 11 (TPC-W shopping mix, sites 2..5)
	for sites := 2; sites <= 5; sites++ {
		log.Printf("[paper] figure11 line=%d-site start", sites)
		line := CurveLine{Label: fmt.Sprintf("%d-site", sites), Sites: sites}
		for j, k := range outstandingLevels {
			t0 := time.Now()
			s, err := runTpcwTrial(seed+int64(20000*sites+100*j), sites, k, 0.20, 10, 21, opsPerWorker)
			if err != nil {
				return PaperResult{Error: "figure11: " + err.Error()}
			}
			log.Printf("[paper] figure11 line=%d-site outstanding=%d done in %v tput=%.1f lat=%.3f",
				sites, k, time.Since(t0).Round(time.Millisecond), s.Throughput, s.LatencyMs)
			line.Points = append(line.Points, CurvePoint{
				Outstanding: k,
				Throughput:  s.Throughput,
				LatencyMs:   s.LatencyMs,
			})
		}
		res.Fig11.Lines = append(res.Fig11.Lines, line)
	}

	// Figure 12 (TPC-W mixes, fixed 2-site)
	fig12Mixes := []struct {
		label   string
		buyProb float64
	}{
		{label: "Browsing mix (5% buy)", buyProb: 0.05},
		{label: "Shopping mix (20% buy)", buyProb: 0.20},
		{label: "Ordering mix (50% buy)", buyProb: 0.50},
	}
	for i, mix := range fig12Mixes {
		log.Printf("[paper] figure12 line=%q start", mix.label)
		line := CurveLine{Label: mix.label, Sites: 2}
		for j, k := range outstandingLevels {
			t0 := time.Now()
			s, err := runTpcwTrial(seed+int64(30000*i+100*j), 2, k, mix.buyProb, 10, 21, opsPerWorker)
			if err != nil {
				return PaperResult{Error: "figure12: " + err.Error()}
			}
			log.Printf("[paper] figure12 line=%q outstanding=%d done in %v tput=%.1f lat=%.3f",
				mix.label, k, time.Since(t0).Round(time.Millisecond), s.Throughput, s.LatencyMs)
			line.Points = append(line.Points, CurvePoint{
				Outstanding: k,
				Throughput:  s.Throughput,
				LatencyMs:   s.LatencyMs,
			})
		}
		res.Fig12.Lines = append(res.Fig12.Lines, line)
	}

	log.Printf("[paper] done seed=%d", seed)
	return res
}

// ── HTTP handler ──────────────────────────────────────────────────────────────

func handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req RunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Sites < 2 {
		req.Sites = 2
	}
	if req.Sites > 5 {
		req.Sites = 5
	}
	if req.Ops < 1 {
		req.Ops = 100
	}
	if req.Ops > 20000 {
		req.Ops = 20000
	}
	if req.Seed == 0 {
		req.Seed = time.Now().UnixNano()
	}

	runMu.Lock()
	defer runMu.Unlock()

	var result BenchResult
	switch req.Scenario {
	case "bank":
		result = runBank(req)
	case "tpcw":
		result = runTpcw(req)
	default:
		result = BenchResult{Error: "unknown scenario: " + req.Scenario}
	}

	if result.Error == "" {
		log.Printf("[bench] scenario=%s sites=%d ops=%d  elapsed=%dms throughput=%.1f ops/s  red=%d(%.1f%%) blue=%d(%.1f%%)  consistent=%v",
			result.Scenario, result.Sites, result.Total,
			result.ElapsedMs, result.Throughput,
			result.Red, float64(result.Red)/float64(result.Total)*100,
			result.Blue, float64(result.Blue)/float64(result.Total)*100,
			result.Consistent,
		)
		for _, name := range result.SiteOrder {
			sl := result.Latencies[name]
			log.Printf("[bench]   %-12s  red_avg=%.2fms(n=%d)  blue_avg=%.2fms(n=%d)",
				name, sl.RedAvgMs, sl.RedCount, sl.BlueAvgMs, sl.BlueCount)
		}
		for _, name := range siteGeoNames[:result.Sites] {
			log.Printf("[bench]   %-12s  state=%s", name, result.States[name])
		}
	} else {
		log.Printf("[bench] error: %s", result.Error)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func handlePaper(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req PaperRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Seed == 0 {
		req.Seed = time.Now().UnixNano()
	}
	if req.OpsPerWorker < 0 {
		req.OpsPerWorker = 0
	}

	runMu.Lock()
	defer runMu.Unlock()

	start := time.Now()
	log.Printf("[paper] request begin from %s", r.RemoteAddr)
	result := buildPaperResult(req)
	log.Printf("[paper] request end in %v error=%v", time.Since(start).Round(time.Millisecond), result.Error != "")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// ── Figure 8c / 8d ────────────────────────────────────────────────────────────

// buildFigure8cd collects BLUE and RED latency samples for a Singapore-located
// client across 2/3/4/5-site configurations, using actual cluster operations
// plus simulated client-to-replica RTT (Table 3) and ±15% Gaussian jitter.
func buildFigure8cd(seed int64) Paper8cdResult {
	const singaporeLoc = 4
	const opsPerConfig = 300
	const jitterStddev = 0.15

	res := Paper8cdResult{
		BlueSamples: make(map[string][]float64),
		RedSamples:  make(map[string][]float64),
	}
	rng := rand.New(rand.NewSource(seed))

	for _, numSites := range []int{2, 3, 4, 5} {
		label := fmt.Sprintf("%d-site", numSites)
		replicaIdx, oneWayRTT := nearestReplicaFor(singaporeLoc, numSites)
		clientRTT := 2 * oneWayRTT
		blueBaseMs := clientRTT + replicaLatencyMs(replicaIdx, numSites, false)
		redBaseMs := clientRTT + replicaLatencyMs(replicaIdx, numSites, true)

		ports, err := findFreePorts(numSites)
		if err != nil {
			return Paper8cdResult{Error: fmt.Sprintf("%s port alloc: %v", label, err)}
		}
		nodes, err := makeCluster(ports)
		if err != nil {
			return Paper8cdResult{Error: fmt.Sprintf("%s cluster: %v", label, err)}
		}

		sc := scenarios.NewBankScenario(nodes, 0.05)
		blueSamples := make([]float64, 0, opsPerConfig)
		redSamples := make([]float64, 0, opsPerConfig)

		for i := 0; i < opsPerConfig; i++ {
			amount := float64(rng.Intn(100) + 1)

			t0 := time.Now()
			sc.Deposit(replicaIdx, amount)
			actual := float64(time.Since(t0).Microseconds()) / 1000.0
			j := math.Max(0.3, 1.0+jitterStddev*rng.NormFloat64())
			blueSamples = append(blueSamples, actual+blueBaseMs*j)

			t0 = time.Now()
			sc.Withdraw(replicaIdx, 0)
			actual = float64(time.Since(t0).Microseconds()) / 1000.0
			j = math.Max(0.3, 1.0+jitterStddev*rng.NormFloat64())
			redSamples = append(redSamples, actual+redBaseMs*j)
		}

		stopAll(nodes)

		blueAvg := 0.0
		for _, v := range blueSamples {
			blueAvg += v
		}
		blueAvg /= float64(len(blueSamples))
		redAvg := 0.0
		for _, v := range redSamples {
			redAvg += v
		}
		redAvg /= float64(len(redSamples))

		log.Printf("[paper8cd] %s  nearest=%s clientRTT=%.0fms  blue_avg=%.1fms  red_avg=%.1fms",
			label, siteGeoNames[replicaIdx], clientRTT, blueAvg, redAvg)

		res.BlueSamples[label] = blueSamples
		res.RedSamples[label] = redSamples
	}
	return res
}

func handlePaper8cd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Seed int64 `json:"seed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Seed == 0 {
		req.Seed = time.Now().UnixNano()
	}

	runMu.Lock()
	defer runMu.Unlock()

	log.Printf("[paper8cd] request begin")
	start := time.Now()
	result := buildFigure8cd(req.Seed)
	log.Printf("[paper8cd] request end in %v", time.Since(start).Round(time.Millisecond))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// ── Main ──────────────────────────────────────────────────────────────────────

func normalizeListenAddr(raw string) (string, error) {
	addr := strings.TrimSpace(raw)
	if addr == "" {
		return "", fmt.Errorf("--addr cannot be empty")
	}
	// Accept common shorthand: `--addr 9000`.
	if _, err := strconv.Atoi(addr); err == nil {
		addr = ":" + addr
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return "", fmt.Errorf("invalid --addr %q: %w", raw, err)
	}
	return addr, nil
}

func displayURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	flag.Parse()
	listenAddr, err := normalizeListenAddr(*addr)
	if err != nil {
		log.Fatal(err)
	}

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}
	http.Handle("/", http.FileServer(http.FS(sub)))
	http.HandleFunc("/api/run", handleRun)
	http.HandleFunc("/api/paper", handlePaper)
	http.HandleFunc("/api/paper8cd", handlePaper8cd)

	log.Printf("RedBlue Web UI → %s", displayURL(listenAddr))
	if err := http.ListenAndServe(listenAddr, nil); err != nil {
		log.Fatal(err)
	}
}
