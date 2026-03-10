// node.go: replica node implementation, TCP-based RedBlue protocol.
// See README for protocol details.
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

// network simulation toggle
var NetworkSimulationEnabled = false

func SetNetworkSimulation(enabled bool) {
	NetworkSimulationEnabled = enabled
}

// persistent TCP connection to one peer
// one RPC in-flight at a time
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

// identify another replica node.
type PeerAddr struct {
	ID   string // site identifier, used as the vector clock key
	Host string
	Port int
}

type Message struct {
	Type    string                 `json:"type"`
	Op      string                 `json:"op,omitempty"`
	Payload map[string]interface{} `json:"payload,omitempty"`
	SiteID  string                 `json:"site_id,omitempty"` // sender's site ID
	Color   Color                  `json:"color,omitempty"`   // shadow op color
	VClock  RBClock                `json:"vclock,omitempty"`  // sender's causal timestamp
}

// buffered op waiting for delivery conditions to be met
type pendingBlue struct {
	senderID string
	color    Color
	op       string
	payload  map[string]interface{}
	vc       RBClock
}

type Response struct {
	Status string                 `json:"status"`
	Msg    string                 `json:"msg,omitempty"`
	State  map[string]interface{} `json:"state,omitempty"`
}

// a single replica in the cluster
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

	// sync RPCs (flush_barrier, apply_red, propose_red)
	connPool map[string]*peerConn
	poolMu   sync.Mutex

	// async apply_blue sends; kept separate from connPool to avoid deadlock
	bluePool   map[string]*peerConn
	bluePoolMu sync.Mutex

	// nil: node is primary
	primaryPeer *PeerAddr

	vclock    RBClock // local causal timestamp
	vclockMu  sync.Mutex
	pending   []pendingBlue // ops waiting for causal predecessors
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

// initVC pre-populates blue clock entries for all sites
// call before Start
func (n *ReplicaNode) InitVC(allSiteIDs []string) {
	n.vclockMu.Lock()
	n.vclock.EnsureSites(allSiteIDs)
	n.vclockMu.Unlock()
}

// sets the red serializer
// call before Start.
func (n *ReplicaNode) SetPrimary(peer PeerAddr) {
	n.primaryPeer = &peer
}

// reports if this node is the red serializer
func (n *ReplicaNode) IsPrimary() bool {
	return n.primaryPeer == nil
}

// the primary-side red serialization: drain blues, flush peers, apply, broadcast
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

// checks if an incoming op's causal dependencies are satisfied
// BLUE: enforces vector clock ordering for causal consistency
// RED: additionally enforces strict global serial ordering
func canDeliver(localVC RBClock, senderID string, color Color, msgVC RBClock) bool {
	if color == Red {
		if localVC.Red+1 != msgVC.Red {
			return false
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
	} else {
		// BLUE 操作检查：
		// 1. 不能跳过 RED 依赖
		if localVC.Red < msgVC.Red {
			return false
		}
		// 2. 同一站点的因果关系：不能跳过发送方的操作序列
		//    确保本地看到的 sender 进度最多比消息落后 1（否则说明有遗漏的操作）
		if localVC.BlueAt(senderID) < msgVC.BlueAt(senderID)-1 {
			return false
		}
		// 3. 其他站点的依赖：本地时钟不能落后于消息中记录的任何站点
		//    这保证了向量时钟的"支配"关系，确保因果依赖已满足
		for site, t := range msgVC.Blue {
			if site != senderID && localVC.BlueAt(site) < t {
				return false
			}
		}
	}
	return true
}

// drain pending ops until no more can be delivered
func (n *ReplicaNode) tryApplyPending() {
	for {
		// snapshot VC without holding two locks at once
		n.vclockMu.Lock()
		localVC := n.vclock.Clone()
		n.vclockMu.Unlock()

		// find the first deliverable op.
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
		// swap with last element, O(1)
		last := len(n.pending) - 1
		n.pending[applied] = n.pending[last]
		n.pending = n.pending[:last]
		n.pendingMu.Unlock()

		fn := n.handlers[p.op]
		n.StateMu.Lock()
		fn(n.State, p.payload)
		n.StateMu.Unlock()

		// advance local clock to max(local, received).
		n.vclockMu.Lock()
		n.vclock.MergeMax(p.vc)
		n.vclockMu.Unlock()
	}
}

func (n *ReplicaNode) RegisterOp(name string, fn ApplyFn) {
	n.handlers[name] = fn
}

// bind TCP and launch goroutines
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
	// close all pooled connections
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
		// buffer until deliverable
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
		n.tryApplyPending()
		n.blueWg.Wait()
		return Response{Status: "ok"}

	case "propose_red":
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

func (n *ReplicaNode) blueWorker() {
	for task := range n.blueQueue {
		task()
		n.blueWg.Done()
	}
}

// lazy init sync conn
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

// lazy init async blue conn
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

// send over async blue conn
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

// rpc sends msg to peer
// if fail, re-dialing
func (n *ReplicaNode) rpc(peer PeerAddr, msg Message) Response {
	pc := n.getPeerConn(peer)
	pc.mu.Lock()
	defer pc.mu.Unlock()

	for attempt := 0; attempt < 2; attempt++ {
		// dial if needed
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
		// EOF/error, drop connection and retry once
		pc.closeConn()
	}
	return Response{Status: "error", Msg: "rpc to " + pc.addr + " failed after reconnect"}
}

// Figure 9 latency model
func GetOperationLatencyMs(isRed bool, outstanding int, numSites int) float64 {
	if !NetworkSimulationEnabled {
		return 0
	}

	// base latency: BLUE ~5ms (local), RED ~90ms (one full RTT for flush+apply)
	// queuing model: BLUE linear, RED super-linear
	var baseLatency float64
	if isRed {
		baseLatency = 90.0
	} else {
		baseLatency = 5.0
	}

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

const redMaxRetries = 3

// calls rpc up to redMaxRetries times with exponential back-off
func (n *ReplicaNode) rpcWithRetry(peer PeerAddr, msg Message) error {
	for i := 0; i < redMaxRetries; i++ {
		resp := n.rpc(peer, msg)
		if resp.Status == "ok" {
			return nil
		}
		if i < redMaxRetries-1 {
			// use exponential back-off
			time.Sleep(time.Duration((i+1)*10) * time.Millisecond)
		}
	}
	return fmt.Errorf("%s to %s:%d failed after %d retries",
		msg.Type, peer.Host, peer.Port, redMaxRetries)
}

func (n *ReplicaNode) AddLog(site, originalOp, generatorMsg, shadowName string, color Color) {
	n.LogMu.Lock()
	n.Logs = append(n.Logs, LogEntry{site, originalOp, generatorMsg, shadowName, color})
	n.LogMu.Unlock()
}

// apply locally, async replicate to peers
func (n *ReplicaNode) ApplyBlue(shadow ShadowOp) {
	// snapshot VC for outgoing msgs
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

// globally serialize
// non-primary forwards to primary via propose_red.
func (n *ReplicaNode) ApplyRed(shadow ShadowOp) {
	if n.primaryPeer != nil {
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
	// primary node
	n.runRedProtocol(shadow)
}

// state snapshot
func (n *ReplicaNode) GetState() map[string]interface{} {
	n.StateMu.Lock()
	defer n.StateMu.Unlock()
	cp := make(map[string]interface{}, len(n.State))
	for k, v := range n.State {
		cp[k] = v
	}
	return cp
}

// set one state field
func (n *ReplicaNode) SetState(key string, value interface{}) {
	n.StateMu.Lock()
	n.State[key] = value
	n.StateMu.Unlock()
}

// wait for all async blue sends
func (n *ReplicaNode) FlushBlues() {
	n.blueWg.Wait()
}
