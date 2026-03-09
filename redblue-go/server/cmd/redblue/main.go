// main.go — Cross-platform RedBlue consistency demo.
//
// Usage:
//   go run ./cmd/redblue [--sites N] bank|tpcw|all
//
// Or build first:
//   go build -o ./bin/redblue ./cmd/redblue
//   ./bin/redblue --sites 3 all
//
// --sites controls how many replica nodes participate (default 2).
// With 2 sites the output matches the OSDI'12 Figure 6 trace exactly.

package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"redblue-go/internal/core"
	"redblue-go/internal/scenarios"
)

// ── Cluster helpers ───────────────────────────────────────────────────────────

// makeCluster creates n replica nodes that all peer with each other.
// Site names are "site-1" … "site-N"; ports are basePort … basePort+N-1.
func makeCluster(n, basePort int) ([]*core.ReplicaNode, error) {
	nodes := make([]*core.ReplicaNode, n)
	for i := 0; i < n; i++ {
		nodes[i] = core.NewReplicaNode(
			fmt.Sprintf("site-%d", i+1),
			"127.0.0.1",
			basePort+i,
		)
	}
	// Collect all site IDs for vector clock initialization.
	allIDs := make([]string, n)
	for i, node := range nodes {
		allIDs[i] = node.ID
	}
	// Wire peers: every node connects to every other node.
	for i := 0; i < n; i++ {
		peers := make([]core.PeerAddr, 0, n-1)
		for j := 0; j < n; j++ {
			if j != i {
				peers = append(peers, core.PeerAddr{
					ID:   fmt.Sprintf("site-%d", j+1),
					Host: "127.0.0.1",
					Port: basePort + j,
				})
			}
		}
		nodes[i].Peers = peers
		nodes[i].InitVC(allIDs)
	}
	// nodes[0] is the primary; all others route red ops through it.
	if n > 1 {
		primary := core.PeerAddr{ID: nodes[0].ID, Host: "127.0.0.1", Port: basePort}
		for i := 1; i < n; i++ {
			nodes[i].SetPrimary(primary)
		}
	}
	// Start all nodes.
	for i, node := range nodes {
		if err := node.Start(); err != nil {
			for k := 0; k < i; k++ {
				nodes[k].Stop()
			}
			return nil, fmt.Errorf("start %s: %w", node.ID, err)
		}
	}
	time.Sleep(50 * time.Millisecond) // allow all servers to bind
	return nodes, nil
}

func stopAll(nodes []*core.ReplicaNode) {
	for _, n := range nodes {
		n.Stop()
	}
}

// ── Display helpers ───────────────────────────────────────────────────────────

func printLogs(nodes []*core.ReplicaNode, title string) {
	sep := strings.Repeat("-", 64)
	fmt.Printf("\n%s\n  %s\n%s\n", sep, title, sep)
	i := 1
	for _, node := range nodes {
		for _, log := range node.Logs {
			colorTag := "[BLUE]"
			if log.Color == core.Red {
				colorTag = "[RED] "
			}
			fmt.Printf("  [%02d] %s | %s\n", i, log.Site, log.OriginalOp)
			fmt.Printf("       generator : %s\n", log.GeneratorMsg)
			fmt.Printf("       shadow    : %s  %s\n\n", log.ShadowName, colorTag)
			i++
		}
	}
}

func printStates(nodes []*core.ReplicaNode) {
	first := nodes[0].GetState()
	consistent := true
	for _, n := range nodes {
		st := n.GetState()
		fmt.Printf("  %-24s: %s\n", n.ID+" state", fmtState(st))
		if !statesEqual(first, st) {
			consistent = false
		}
	}
	if consistent {
		fmt.Println("  Replicas: [OK] consistent")
	} else {
		fmt.Println("  Replicas: [!!] diverged")
	}
}

// fmtState prints state with sorted keys; float64 whole numbers shown as int.
func fmtState(state map[string]interface{}) string {
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(state))
	for _, k := range keys {
		v := state[k]
		if f, ok := v.(float64); ok && f == float64(int64(f)) {
			parts = append(parts, fmt.Sprintf("%s:%d", k, int64(f)))
		} else {
			parts = append(parts, fmt.Sprintf("%s:%v", k, v))
		}
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func statesEqual(a, b map[string]interface{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			return false
		}
		if fmt.Sprintf("%v", av) != fmt.Sprintf("%v", bv) {
			return false
		}
	}
	return true
}

// ── Runners ───────────────────────────────────────────────────────────────────

func runBank(n int) {
	nodes, err := makeCluster(n, 8100)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	defer stopAll(nodes)

	title := fmt.Sprintf("BANK DEMO  (%d sites, OSDI'12 RedBlue)", n)
	scenarios.NewBankScenario(nodes, 0.05).RunDemo()
	printLogs(nodes, title)
	printStates(nodes)
}

func runTpcw(n int) {
	nodes, err := makeCluster(n, 8200)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	defer stopAll(nodes)

	title := fmt.Sprintf("TPC-W DEMO  (%d sites, doCart + doBuyConfirm)", n)
	scenarios.NewTpcwScenario(nodes, 10, 21).RunDemo()
	printLogs(nodes, title)
	printStates(nodes)
}

// ── Entry point ───────────────────────────────────────────────────────────────

func main() {
	sites := flag.Int("sites", 2, "number of replica sites (>= 2)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: redblue [--sites N] bank|tpcw|all")
		flag.PrintDefaults()
	}
	flag.Parse()

	if *sites < 2 {
		fmt.Fprintln(os.Stderr, "error: --sites must be >= 2")
		os.Exit(1)
	}

	args := flag.Args()
	if len(args) < 1 {
		flag.Usage()
		os.Exit(1)
	}

	switch args[0] {
	case "bank":
		runBank(*sites)
	case "tpcw":
		runTpcw(*sites)
	case "all":
		runBank(*sites)
		runTpcw(*sites)
	default:
		fmt.Fprintf(os.Stderr, "unknown scenario: %s\n", args[0])
		os.Exit(1)
	}
}
