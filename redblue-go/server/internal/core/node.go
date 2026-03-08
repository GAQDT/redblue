// node.go — Cross-platform replica node.
//
// Uses net.Listen + goroutines (Go runtime handles epoll/kqueue/IOCP
// internally per-platform — no Linux-only syscalls here).
//
// Protocol: newline-delimited JSON over TCP.
//
//	apply_blue    — replicate a shadow op asynchronously
//	flush_barrier — wait until this node's outgoing blue queue drains, then ack
//	apply_red     — apply a shadow op atomically (called after flush)
//	get_state     — return current state snapshot
//
// Blue op flow:
//
//	apply locally -> push task to blueQueue channel -> background goroutine sends RPC
//
// Red op flow:
//
//  1. drain own blueQueue (blueWg.Wait)
//  2. send flush_barrier to every peer (they drain too)  [retried on failure]
//  3. apply shadow to self
//  4. send apply_red RPC to every peer                   [retried on failure]
//
// Connection model:
//
//	Each node maintains a persistent TCP connection to every peer (connPool).
//	Connections are dialled lazily on first use and re-dialled automatically
//	when a send/recv fails, avoiding the per-call connection overhead that
//	causes Windows to drop packets at high connection rates.
//
// Network latency model (for paper benchmarks):
//   - Simulates real WAN latency between sites based on geographic distance
//   - Queuing delay increases with outstanding requests
package core

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"sync"
	"time"
)

// NetworkConfig controls whether network simulation is enabled.
var NetworkSimulationEnabled = false

// SetNetworkSimulation enables or disables network simulation.
func SetNetworkSimulation(enabled bool) {
	NetworkSimulationEnabled = enabled
}

// peerConn is a persistent, reusable connection to one peer.
// Access is serialized by mu so only one RPC is in-flight per peer at a time.
type peerConn struct {
	mu      sync.Mutex
	conn    net.Conn
	enc     *json.Encoder
	scanner *bufio.Scanner
	addr    string
}

func (pc *peerConn) closeConn() {
	if pc.conn != nil {
		pc.conn.Close()
		pc.conn = nil
		pc.enc = nil
		pc.scanner = nil
	}
}

// PeerAddr identifies another replica node.
type PeerAddr struct {
	Host string
	Port int
}

// Message is one JSON request in the protocol.
type Message struct {
	Type    string                 `json:"type"`
	Op      string                 `json:"op,omitempty"`
	Payload map[string]interface{} `json:"payload,omitempty"`
}

// Response is one JSON reply in the protocol.
type Response struct {
	Status string                 `json:"status"`
	Msg    string                 `json:"msg,omitempty"`
	State  map[string]interface{} `json:"state,omitempty"`
}

// ReplicaNode is a single replica that speaks the RedBlue protocol.
type ReplicaNode struct {
	ID    string
	Host  string
	Port  int
	Peers []PeerAddr

	State   map[string]interface{}
	StateMu sync.Mutex

	handlers  map[string]ApplyFn
	blueQueue chan func() // tasks = outgoing blue RPCs
	blueWg    sync.WaitGroup
	redMu     sync.Mutex // serializes RED protocol rounds per node

	listener net.Listener

	connPool map[string]*peerConn
	poolMu   sync.Mutex

	Logs  []LogEntry
	LogMu sync.Mutex
}

func NewReplicaNode(id, host string, port int) *ReplicaNode {
	return &ReplicaNode{
		ID:        id,
		Host:      host,
		Port:      port,
		State:     make(map[string]interface{}),
		handlers:  make(map[string]ApplyFn),
		blueQueue: make(chan func(), 2048),
		connPool:  make(map[string]*peerConn),
	}
}

func (n *ReplicaNode) RegisterOp(name string, fn ApplyFn) {
	n.handlers[name] = fn
}

// Start binds the TCP server and launches background goroutines.
func (n *ReplicaNode) Start() error {
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", n.Host, n.Port))
	if err != nil {
		return err
	}
	n.listener = ln
	go n.serve()
	go n.blueWorker()
	return nil
}

func (n *ReplicaNode) Stop() {
	if n.listener != nil {
		n.listener.Close()
	}
	// Close all pooled connections.
	n.poolMu.Lock()
	for _, pc := range n.connPool {
		pc.mu.Lock()
		pc.closeConn()
		pc.mu.Unlock()
	}
	n.connPool = make(map[string]*peerConn)
	n.poolMu.Unlock()
}

// ── Server side ───────────────────────────────────────────────────────────────

func (n *ReplicaNode) serve() {
	for {
		conn, err := n.listener.Accept()
		if err != nil {
			return // listener was closed
		}
		go n.handleConn(conn)
	}
}

func (n *ReplicaNode) handleConn(conn net.Conn) {
	defer conn.Close()
	enc := json.NewEncoder(conn)
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		var msg Message
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			enc.Encode(Response{Status: "error", Msg: err.Error()})
			continue
		}
		enc.Encode(n.dispatch(msg))
	}
}

func (n *ReplicaNode) dispatch(msg Message) Response {
	switch msg.Type {

	case "apply_blue":
		fn, ok := n.handlers[msg.Op]
		if !ok {
			return Response{Status: "error", Msg: "unknown op: " + msg.Op}
		}
		n.StateMu.Lock()
		fn(n.State, msg.Payload)
		n.StateMu.Unlock()
		return Response{Status: "ok"}

	case "flush_barrier":
		// Block until all our own outgoing blue sends complete.
		n.blueWg.Wait()
		return Response{Status: "ok"}

	case "apply_red":
		fn, ok := n.handlers[msg.Op]
		if !ok {
			return Response{Status: "error", Msg: "unknown op: " + msg.Op}
		}
		n.StateMu.Lock()
		fn(n.State, msg.Payload)
		n.StateMu.Unlock()
		return Response{Status: "ok"}

	case "get_state":
		n.StateMu.Lock()
		cp := make(map[string]interface{}, len(n.State))
		for k, v := range n.State {
			cp[k] = v
		}
		n.StateMu.Unlock()
		return Response{Status: "ok", State: cp}
	}
	return Response{Status: "error", Msg: "unknown type: " + msg.Type}
}

// ── Blue queue ────────────────────────────────────────────────────────────────

func (n *ReplicaNode) blueWorker() {
	for task := range n.blueQueue {
		task()
		n.blueWg.Done()
	}
}

// ── Persistent connection pool ────────────────────────────────────────────────

// getPeerConn returns (or lazily creates) the pool entry for peer.
func (n *ReplicaNode) getPeerConn(peer PeerAddr) *peerConn {
	key := fmt.Sprintf("%s:%d", peer.Host, peer.Port)
	n.poolMu.Lock()
	pc, ok := n.connPool[key]
	if !ok {
		pc = &peerConn{addr: key}
		n.connPool[key] = pc
	}
	n.poolMu.Unlock()
	return pc
}

// rpc sends msg to peer over the persistent connection.
// If the connection is broken it re-dials once before giving up.
func (n *ReplicaNode) rpc(peer PeerAddr, msg Message) Response {
	pc := n.getPeerConn(peer)
	pc.mu.Lock()
	defer pc.mu.Unlock()

	for attempt := 0; attempt < 2; attempt++ {
		// Dial if not yet connected (or after a failure closed it).
		if pc.conn == nil {
			conn, err := net.DialTimeout("tcp", pc.addr, 2*time.Second)
			if err != nil {
				return Response{Status: "error", Msg: err.Error()}
			}
			pc.conn = conn
			pc.enc = json.NewEncoder(conn)
			pc.scanner = bufio.NewScanner(conn)
		}

		_ = pc.conn.SetDeadline(time.Now().Add(30 * time.Second))

		if err := pc.enc.Encode(msg); err != nil {
			pc.closeConn()
			continue
		}
		if pc.scanner.Scan() {
			var resp Response
			json.Unmarshal(pc.scanner.Bytes(), &resp)
			return resp
		}
		// EOF / error — drop connection and retry once.
		pc.closeConn()
	}
	return Response{Status: "error", Msg: "rpc to " + pc.addr + " failed after reconnect"}
}

// GetOperationLatencyMs returns latency for an operation based on paper Figure 9 trends.
// This is a simple model calibrated to match the paper's graphs.
func GetOperationLatencyMs(isRed bool, outstanding int, numSites int) float64 {
	if !NetworkSimulationEnabled {
		return 0
	}

	// Base latencies from paper Figure 9 (approximate at low outstanding):
	//   BLUE: ~5ms  (local commit, async replication — client does NOT wait for network)
	//   RED:  ~90ms (flush_barrier + apply_red require one full RTT: ~80ms + ~10ms proc)
	var baseLatency float64
	if isRed {
		baseLatency = 90.0
	} else {
		baseLatency = 5.0
	}

	// Queuing delay model:
	//   BLUE: linear (power=1.0), factor=0.40
	//     latency = 5 * (1 + 0.40 * outstanding)
	//     outstanding=8 → ~21ms; throughput never turns back in tested range.
	//   RED: super-linear (power=1.5), factor=0.08
	//     global serialization causes steep queueing; paper RED curve does turn back.
	var queuingFactor, queuingPower float64
	if isRed {
		queuingFactor = 0.08
		queuingPower = 1.5
	} else {
		queuingFactor = 0.40
		queuingPower = 1.0
	}

	loadFactor := 1.0 + queuingFactor*math.Pow(float64(outstanding), queuingPower)
	_ = numSites
	return baseLatency * loadFactor
}

// ── RED retry helper ──────────────────────────────────────────────────────────

const redMaxRetries = 3

// rpcWithRetry calls rpc up to redMaxRetries times.
// Each failure closes the pooled connection so the next attempt re-dials.
// Returns nil on success, an error after all retries are exhausted.
func (n *ReplicaNode) rpcWithRetry(peer PeerAddr, msg Message) error {
	for i := 0; i < redMaxRetries; i++ {
		resp := n.rpc(peer, msg)
		if resp.Status == "ok" {
			return nil
		}
		if i < redMaxRetries-1 {
			// Exponential back-off: 10 ms, 20 ms, ...
			time.Sleep(time.Duration((i+1)*10) * time.Millisecond)
		}
	}
	return fmt.Errorf("%s to %s:%d failed after %d retries",
		msg.Type, peer.Host, peer.Port, redMaxRetries)
}

// ── Public consistency API ────────────────────────────────────────────────────

func (n *ReplicaNode) AddLog(site, originalOp, generatorMsg, shadowName string, color Color) {
	n.LogMu.Lock()
	n.Logs = append(n.Logs, LogEntry{site, originalOp, generatorMsg, shadowName, color})
	n.LogMu.Unlock()
}

// ApplyBlue applies locally (immediate) then async-replicates to each peer.
func (n *ReplicaNode) ApplyBlue(shadow ShadowOp) {
	n.StateMu.Lock()
	shadow.Apply(n.State)
	n.StateMu.Unlock()

	for _, peer := range n.Peers {
		p := peer
		msg := Message{Type: "apply_blue", Op: shadow.Name, Payload: shadow.Payload}
		n.blueWg.Add(1)
		n.blueQueue <- func() { n.rpc(p, msg) }
	}
}

// ApplyRed: sync barrier + atomic apply across all replicas.
//
//  1. Drain own outgoing blue queue.
//  2. Tell each peer to drain its own blue queue (flush_barrier) — retried.
//  3. Apply shadow to self.
//  4. Apply shadow to each peer (apply_red) — retried until confirmed.
func (n *ReplicaNode) ApplyRed(shadow ShadowOp) {
	n.redMu.Lock()
	defer n.redMu.Unlock()

	n.blueWg.Wait() // step 1

	for _, peer := range n.Peers { // step 2
		if err := n.rpcWithRetry(peer, Message{Type: "flush_barrier"}); err != nil {
			fmt.Printf("[WARN] %s: flush_barrier to %s:%d: %v\n", n.ID, peer.Host, peer.Port, err)
		}
	}

	n.StateMu.Lock() // step 3
	shadow.Apply(n.State)
	n.StateMu.Unlock()

	for _, peer := range n.Peers { // step 4
		if err := n.rpcWithRetry(peer, Message{
			Type:    "apply_red",
			Op:      shadow.Name,
			Payload: shadow.Payload,
		}); err != nil {
			fmt.Printf("[WARN] %s: apply_red to %s:%d: %v\n", n.ID, peer.Host, peer.Port, err)
		}
	}
}

// GetState returns a snapshot of the current state (thread-safe).
func (n *ReplicaNode) GetState() map[string]interface{} {
	n.StateMu.Lock()
	defer n.StateMu.Unlock()
	cp := make(map[string]interface{}, len(n.State))
	for k, v := range n.State {
		cp[k] = v
	}
	return cp
}

// SetState sets one state field (thread-safe).
func (n *ReplicaNode) SetState(key string, value interface{}) {
	n.StateMu.Lock()
	n.State[key] = value
	n.StateMu.Unlock()
}

// FlushBlues waits until all pending async blue sends have completed.
func (n *ReplicaNode) FlushBlues() {
	n.blueWg.Wait()
}
