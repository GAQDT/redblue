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
	"math/rand"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"redblue-go/internal/core"
	"redblue-go/internal/scenarios"
)

//go:embed web
var webFS embed.FS

// ── Request / Response ────────────────────────────────────────────────────────

type RunRequest struct {
	Scenario     string  `json:"scenario"`      // "bank" | "tpcw"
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
	Error      string                 `json:"error,omitempty"`
}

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
		nodes[i] = core.NewReplicaNode(fmt.Sprintf("site-%d", i+1), "127.0.0.1", ports[i])
	}
	for i := 0; i < n; i++ {
		peers := make([]core.PeerAddr, 0, n-1)
		for j := 0; j < n; j++ {
			if j != i {
				peers = append(peers, core.PeerAddr{Host: "127.0.0.1", Port: ports[j]})
			}
		}
		nodes[i].Peers = peers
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

	total, red, blue := 0, 0, 0
	redLat  := make([]latAccum, req.Sites)
	blueLat := make([]latAccum, req.Sites)
	start := time.Now()

	for i := 0; i < req.Ops; i++ {
		idx := i % req.Sites
		r := rng.Float64()
		if r < req.WithdrawProb {
			amount := float64(rng.Intn(50) + 1)
			t0 := time.Now()
			color := sc.Withdraw(idx, amount)
			ms := float64(time.Since(t0).Microseconds()) / 1000.0
			if color == core.Red {
				red++
				redLat[idx].add(ms)
			} else {
				blue++
				blueLat[idx].add(ms)
			}
		} else if r < req.WithdrawProb+req.DepositProb {
			amount := float64(rng.Intn(100) + 1)
			t0 := time.Now()
			sc.Deposit(idx, amount)
			blueLat[idx].add(float64(time.Since(t0).Microseconds()) / 1000.0)
			blue++
		} else {
			t0 := time.Now()
			sc.AccrueInterest(idx)
			blueLat[idx].add(float64(time.Since(t0).Microseconds()) / 1000.0)
			blue++
		}
		total++
	}
	for _, n := range nodes {
		n.FlushBlues()
	}
	elapsed := time.Since(start)

	latencies := make(map[string]SiteLatency, req.Sites)
	for i := 0; i < req.Sites; i++ {
		latencies[fmt.Sprintf("site-%d", i+1)] = SiteLatency{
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

	total, red, blue := 0, 0, 0
	redLat  := make([]latAccum, req.Sites)
	blueLat := make([]latAccum, req.Sites)
	start := time.Now()

	for i := 0; i < req.Ops; i++ {
		idx := i % req.Sites
		if rng.Float64() < req.BuyProb {
			t0 := time.Now()
			color := sc.DoBuyConfirm(idx)
			ms := float64(time.Since(t0).Microseconds()) / 1000.0
			if color == core.Red {
				red++
				redLat[idx].add(ms)
			} else {
				blue++
				blueLat[idx].add(ms)
			}
		} else {
			qty := float64(rng.Intn(5) + 1)
			t0 := time.Now()
			sc.DoCart(idx, qty)
			blueLat[idx].add(float64(time.Since(t0).Microseconds()) / 1000.0)
			blue++
		}
		total++
	}
	for _, n := range nodes {
		n.FlushBlues()
	}
	elapsed := time.Since(start)

	latencies := make(map[string]SiteLatency, req.Sites)
	for i := 0; i < req.Sites; i++ {
		latencies[fmt.Sprintf("site-%d", i+1)] = SiteLatency{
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
	}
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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// ── Main ──────────────────────────────────────────────────────────────────────

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	flag.Parse()

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}
	http.Handle("/", http.FileServer(http.FS(sub)))
	http.HandleFunc("/api/run", handleRun)

	log.Printf("RedBlue Web UI → http://localhost%s", *addr)
	if err := http.ListenAndServe(*addr, nil); err != nil {
		log.Fatal(err)
	}
}
