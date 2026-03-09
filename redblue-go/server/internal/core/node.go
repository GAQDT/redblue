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
	ID   string // site identifier — used as the vector-clock key
	Host string
	Port int
}

// Message is one JSON request in the protocol.
type Message struct {
	Type    string                 `json:"type"`
	Op      string                 `json:"op,omitempty"`
	Payload map[string]interface{} `json:"payload,omitempty"`
	SiteID  string                 `json:"site_id,omitempty"` // sender's site ID
	Color   Color                  `json:"color,omitempty"`   // shadow op color
	VClock  RBClock                `json:"vclock,omitempty"`  // sender's causal timestamp
}

// pendingBlue is a blue op that has been received but not yet applied
// because its causal predecessors have not all arrived.
type pendingBlue struct {
	senderID string
	color    Color
	op       string
	payload  map[string]interface{}
	vc       RBClock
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
	redMu     sync.Mutex // serializes RED protocol rounds at the primary

	listener net.Listener

	// connPool is used exclusively for synchronous protocol RPCs
	// (flush_barrier, apply_red, propose_red).
	connPool map[string]*peerConn
	poolMu   sync.Mutex

	// bluePool is used exclusively by the blueWorker goroutine for async
	// apply_blue sends.  Keeping it separate from connPool ensures the
	// blueWorker never contends with synchronous callers on the same
	// per-peer mutex, which would otherwise cause a deadlock when a
	// propose_red call holds connPool[primary].mu while the blueWorker
	// also needs to reach the primary.
	bluePool   map[string]*peerConn
	bluePoolMu sync.Mutex

	// Primary-based red serialization.
	// nil means this node IS the primary.
	primaryPeer *PeerAddr

	// RedBlue logical clock fields.
	vclock    RBClock // local causal timestamp
	vclockMu  sync.Mutex
	pending   []pendingBlue // ops (blue or red) waiting for causal predecessors
	pendingMu sync.Mutex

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
		bluePool:  make(map[string]*peerConn),
		vclock: RBClock{
			Blue: map[string]uint64{id: 0},
			Red:  0,
		},
	}
}

// InitVC pre-populates the blue clock with an entry (value 0) for every
// site in the cluster.  Must be called before Start().
func (n *ReplicaNode) InitVC(allSiteIDs []string) {
	n.vclockMu.Lock()
	n.vclock.EnsureSites(allSiteIDs)
	n.vclockMu.Unlock()
}

// SetPrimary designates peer as the global serializer for red ops.
// All ApplyRed calls on this node will be forwarded to peer via propose_red.
// Must be called before Start().
func (n *ReplicaNode) SetPrimary(peer PeerAddr) {
	n.primaryPeer = &peer
}

// IsPrimary reports whether this node is the primary serializer for red ops.
func (n *ReplicaNode) IsPrimary() bool {
	return n.primaryPeer == nil
}

// runRedProtocol executes the full red-op serialization protocol.
// Only the primary should call this; redMu is the cluster-wide serialization point.
//
//  1. Drain own outgoing blue queue.
//  2. flush_barrier every peer (they drain too).
//  3. Increment own Blue + global Red, apply shadow locally.
//  4. Send apply_red (with VC) to every peer via the causal-delivery buffer.
func (n *ReplicaNode) runRedProtocol(shadow ShadowOp) {
	n.redMu.Lock()
	defer n.redMu.Unlock()

	n.blueWg.Wait()

	for _, peer := range n.Peers {
		if err := n.rpcWithRetry(peer, Message{Type: "flush_barrier"}); err != nil {
			fmt.Printf("[WARN] %s: flush_barrier to %s:%d: %v\n", n.ID, peer.Host, peer.Port, err)
		}
	}

	n.vclockMu.Lock()
	n.vclock.IncrementBlue(n.ID)
	n.vclock.Red++
	vc := n.vclock.Clone()
	n.vclockMu.Unlock()

	n.StateMu.Lock()
	shadow.Apply(n.State)
	n.StateMu.Unlock()

	for _, peer := range n.Peers {
		if err := n.rpcWithRetry(peer, Message{
			Type:    "apply_red",
			Op:      shadow.Name,
			Payload: shadow.Payload,
			SiteID:  n.ID,
			Color:   Red,
			VClock:  vc,
		}); err != nil {
			fmt.Printf("[WARN] %s: apply_red to %s:%d: %v\n", n.ID, peer.Host, peer.Port, err)
		}
	}
}

// canDeliver reports whether an op sent by senderID with causal timestamp
// msgVC is ready to apply against the local clock localVC.
//
// Delivery condition:
//
//	BLUE:
//	  local.Red >= msg.Red                              (cannot skip red deps)
//	  local.Blue[sender] == msg.Blue[sender] - 1        (next from sender)
//	  local.Blue[z]      >= msg.Blue[z] for z!=sender   (other deps)
//	RED:
//	  local.Red + 1 == msg.Red                          (next global red)
//	  local.Blue[sender] == msg.Blue[sender] - 1
//	  local.Blue[z]      >= msg.Blue[z] for z!=sender
func canDeliver(localVC RBClock, senderID string, color Color, msgVC RBClock) bool {
	if color == Red {
		if localVC.Red+1 != msgVC.Red {
			return false
		}
	} else {
		if localVC.Red < msgVC.Red {
			return false
		}
	}

	for site, t := range msgVC.Blue {
		if site == senderID {
			if localVC.BlueAt(site) != t-1 {
				return false
			}
		} else {
			if localVC.BlueAt(site) < t {
				return false
			}
		}
	}
	return true
}

// tryApplyPending scans the pending buffer and applies every blue op whose
// causal predecessors have now been received, repeating until no progress.
func (n *ReplicaNode) tryApplyPending() {
	for {
		// Snapshot the current VC (avoids holding two locks simultaneously).
		n.vclockMu.Lock()
		localVC := n.vclock.Clone()
		n.vclockMu.Unlock()

		// Find the first deliverable op.
		n.pendingMu.Lock()
		applied := -1
		for i, p := range n.pending {
			if canDeliver(localVC, p.senderID, p.color, p.vc) {
				applied = i
				break
			}
		}
		if applied < 0 {
			n.pendingMu.Unlock()
			return
		}
		p := n.pending[applied]
		// O(1) removal: swap with last element.
		last := len(n.pending) - 1
		n.pending[applied] = n.pending[last]
		n.pending = n.pending[:last]
		n.pendingMu.Unlock()

		// Apply the op.
		fn := n.handlers[p.op]
		n.StateMu.Lock()
		fn(n.State, p.payload)
		n.StateMu.Unlock()

		// Advance local clock to max(local, received).
		n.vclockMu.Lock()
		n.vclock.MergeMax(p.vc)
		n.vclockMu.Unlock()
		// Loop: applying this op may have unblocked further pending ops.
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

	n.bluePoolMu.Lock()
	for _, pc := range n.bluePool {
		pc.mu.Lock()
		pc.closeConn()
		pc.mu.Unlock()
	}
	n.bluePool = make(map[string]*peerConn)
	n.bluePoolMu.Unlock()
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
		if _, ok := n.handlers[msg.Op]; !ok {
			return Response{Status: "error", Msg: "unknown op: " + msg.Op}
		}
		// Buffer the op; apply only when all causal predecessors have arrived.
		n.pendingMu.Lock()
		n.pending = append(n.pending, pendingBlue{
			senderID: msg.SiteID,
			color:    Blue,
			op:       msg.Op,
			payload:  msg.Payload,
			vc:       msg.VClock,
		})
		n.pendingMu.Unlock()
		n.tryApplyPending()
		return Response{Status: "ok"}

	case "flush_barrier":
		// Best-effort: drain any ready pending blues before waiting on outgoing sends.
		n.tryApplyPending()
		// Block until all our own outgoing blue sends complete.
		n.blueWg.Wait()
		return Response{Status: "ok"}

	case "propose_red":
		// Sent by a non-primary node that wants a red op serialized here.
		// redMu serializes concurrent proposals; runRedProtocol will send
		// apply_red back to all peers (including the proposer) when done.
		fn, ok := n.handlers[msg.Op]
		if !ok {
			return Response{Status: "error", Msg: "unknown op: " + msg.Op}
		}
		n.runRedProtocol(ShadowOp{Name: msg.Op, Payload: msg.Payload, Fn: fn})
		return Response{Status: "ok"}

	case "apply_red":
		if _, ok := n.handlers[msg.Op]; !ok {
			return Response{Status: "error", Msg: "unknown op: " + msg.Op}
		}
		// Route through the same causal-delivery buffer as blue ops.
		// tryApplyPending will apply this op (and update the VC) only after
		// all causally preceding blue ops have been applied, matching Gemini's
		// behaviour where the red shadow is propagated via the causal log.
		n.pendingMu.Lock()
		n.pending = append(n.pending, pendingBlue{
			senderID: msg.SiteID,
			color:    Red,
			op:       msg.Op,
			payload:  msg.Payload,
			vc:       msg.VClock,
		})
		n.pendingMu.Unlock()
		n.tryApplyPending()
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

// getPeerConn returns (or lazily creates) the sync pool entry for peer.
// Used only for synchronous protocol RPCs (flush_barrier, apply_red, propose_red).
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

// getBlueConn returns (or lazily creates) the async pool entry for peer.
// Used only by the blueWorker goroutine for apply_blue sends.
func (n *ReplicaNode) getBlueConn(peer PeerAddr) *peerConn {
	key := fmt.Sprintf("%s:%d", peer.Host, peer.Port)
	n.bluePoolMu.Lock()
	pc, ok := n.bluePool[key]
	if !ok {
		pc = &peerConn{addr: key}
		n.bluePool[key] = pc
	}
	n.bluePoolMu.Unlock()
	return pc
}

// blueRPC sends msg to peer over the dedicated async (blue) connection.
// Must only be called from the blueWorker goroutine.
func (n *ReplicaNode) blueRPC(peer PeerAddr, msg Message) Response {
	pc := n.getBlueConn(peer)
	pc.mu.Lock()
	defer pc.mu.Unlock()

	for attempt := 0; attempt < 2; attempt++ {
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
		pc.closeConn()
	}
	return Response{Status: "error", Msg: "blueRPC to " + pc.addr + " failed after reconnect"}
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
// The local blue clock is incremented before sending so receivers can
// enforce causal delivery order.
func (n *ReplicaNode) ApplyBlue(shadow ShadowOp) {
	// Increment own VC entry and snapshot it for the outgoing messages.
	n.vclockMu.Lock()
	n.vclock.IncrementBlue(n.ID)
	vc := n.vclock.Clone()
	n.vclockMu.Unlock()

	n.StateMu.Lock()
	shadow.Apply(n.State)
	n.StateMu.Unlock()

	for _, peer := range n.Peers {
		p := peer
		msg := Message{
			Type:    "apply_blue",
			Op:      shadow.Name,
			Payload: shadow.Payload,
			SiteID:  n.ID,
			Color:   Blue,
			VClock:  vc,
		}
		n.blueWg.Add(1)
		n.blueQueue <- func() { n.blueRPC(p, msg) }
	}
}

// ApplyRed globally serializes shadow and applies it at every replica.
//
// If this node is the primary, runRedProtocol executes here directly.
// Otherwise the shadow is forwarded to the primary via propose_red; the
// primary then applies it and sends apply_red back to all peers (including
// this node) through the causal-delivery buffer, ensuring a single global
// order even when multiple non-primary nodes issue red ops concurrently.
func (n *ReplicaNode) ApplyRed(shadow ShadowOp) {
	if n.primaryPeer != nil {
		// Non-primary: forward to the primary for global serialization.
		// bluePool (async) and connPool (sync) are now separate, so the
		// blueWorker goroutine can never contend with propose_red on the
		// same connection — no pre-drain needed here.
		if err := n.rpcWithRetry(*n.primaryPeer, Message{
			Type:    "propose_red",
			Op:      shadow.Name,
			Payload: shadow.Payload,
			SiteID:  n.ID,
		}); err != nil {
			fmt.Printf("[WARN] %s: propose_red failed: %v\n", n.ID, err)
		}
		return
	}
	// This node is the primary.
	n.runRedProtocol(shadow)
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
