// tpcw.go — Simplified TPC-W e-commerce scenario.
//
// Operations:
//
//	doCart(qty)       — local session update; NOT replicated     [BLUE local]
//	doBuyConfirm()    — reads cart qty, then:
//	  projected >= threshold  -> doBuyConfirmDecre'(qty)   [RED]
//	  net_change > 0          -> doBuyConfirmIncre'(delta) [BLUE]  restock path
//	  else                    -> doBuyConfirmFail'()        [BLUE]  no-op
//
// Supports N sites. RunDemo assigns each site a cart qty of 2, then every
// site confirms. Early sites take the RED path; once stock dips below
// threshold a restock BLUE op kicks in; subsequent sites see replenished
// stock and may take RED again.
package scenarios

import (
	"fmt"
	"redblue-go/internal/core"
)

// ── Shadow apply functions ────────────────────────────────────────────────────

func tpcwDecre(state, payload map[string]interface{}) {
	state["stock"] = state["stock"].(float64) - payload["qty"].(float64)
}

func tpcwIncre(state, payload map[string]interface{}) {
	state["stock"] = state["stock"].(float64) + payload["delta"].(float64)
}

func tpcwNoop(_, _ map[string]interface{}) {}

// ── Scenario ──────────────────────────────────────────────────────────────────

type TpcwScenario struct {
	Nodes     []*core.ReplicaNode
	Threshold float64
	Restock   float64
	// carts holds each site's local session cart — not replicated shared state.
	carts []float64
}

// NewTpcwScenario initialises N replica nodes for the TPC-W scenario.
// Initial stock = 5*N+5, so there is meaningful RED/BLUE interplay at any N.
func NewTpcwScenario(nodes []*core.ReplicaNode, threshold, restock float64) *TpcwScenario {
	initStock := float64(5*len(nodes) + 5)
	for _, n := range nodes {
		n.State = map[string]interface{}{"stock": initStock}
		n.RegisterOp("doBuyConfirmDecre'", tpcwDecre)
		n.RegisterOp("doBuyConfirmIncre'", tpcwIncre)
		n.RegisterOp("doBuyConfirmFail'", tpcwNoop)
	}
	return &TpcwScenario{
		Nodes:     nodes,
		Threshold: threshold,
		Restock:   restock,
		carts:     make([]float64, len(nodes)),
	}
}

// ── Generators ────────────────────────────────────────────────────────────────

// DoCart is a local-only cart update — not replicated to other sites.
func (t *TpcwScenario) DoCart(idx int, qty float64) {
	if qty <= 0 {
		return
	}
	t.carts[idx] += qty
	n := t.Nodes[idx]
	n.AddLog(n.ID, fmt.Sprintf("doCart(qty=%g)", qty),
		"local session update only; no shared-stock side effects",
		fmt.Sprintf("doCart'(+%g)", qty), core.Blue)
}

// DoBuyConfirm decides red vs blue based on current local stock.
func (t *TpcwScenario) DoBuyConfirm(idx int) core.Color {
	qty := t.carts[idx]
	color := t.DoBuyConfirmWithQty(idx, qty)
	t.carts[idx] = 0
	return color
}

// DoBuyConfirmWithQty applies buy-confirm logic with an explicit qty.
// This is useful for benchmark workloads where each virtual user has an
// independent request stream (without shared cart state).
func (t *TpcwScenario) DoBuyConfirmWithQty(idx int, qty float64) core.Color {
	n := t.Nodes[idx]
	stock := n.GetState()["stock"].(float64)

	if qty <= 0 {
		n.AddLog(n.ID, "doBuyConfirm(qty=0)", "empty cart, no shadow emitted",
			"doBuyConfirmSkip'()", core.Blue)
		return core.Blue
	}

	projected := stock - qty

	if projected >= t.Threshold {
		shadow := core.ShadowOp{
			Name:    "doBuyConfirmDecre'",
			Color:   core.Red,
			Payload: map[string]interface{}{"qty": qty},
			Fn:      tpcwDecre,
		}
		n.AddLog(n.ID, fmt.Sprintf("doBuyConfirm(qty=%g)", qty),
			fmt.Sprintf("projected %g-%g=%g >= %g -> RED decrement (globally serialized)",
				stock, qty, projected, t.Threshold),
			fmt.Sprintf("doBuyConfirmDecre'(qty=%g)", qty), core.Red)
		n.ApplyRed(shadow)
		return core.Red
	}

	net := t.Restock - qty
	if net > 0 {
		shadow := core.ShadowOp{
			Name:    "doBuyConfirmIncre'",
			Color:   core.Blue,
			Payload: map[string]interface{}{"delta": net},
			Fn:      tpcwIncre,
		}
		n.AddLog(n.ID, fmt.Sprintf("doBuyConfirm(qty=%g)", qty),
			fmt.Sprintf("projected %g < %g; restock path: net=%g-%g=%g > 0 -> BLUE incre",
				projected, t.Threshold, t.Restock, qty, net),
			fmt.Sprintf("doBuyConfirmIncre'(delta=+%g)", net), core.Blue)
		n.ApplyBlue(shadow)
		return core.Blue
	}

	shadow := core.ShadowOp{
		Name:    "doBuyConfirmFail'",
		Color:   core.Blue,
		Payload: map[string]interface{}{},
		Fn:      tpcwNoop,
	}
	n.AddLog(n.ID, fmt.Sprintf("doBuyConfirm(qty=%g)", qty),
		fmt.Sprintf("net=%g <= 0; cannot guarantee invariant -> BLUE no-op", net),
		"doBuyConfirmFail'()", core.Blue)
	n.ApplyBlue(shadow)
	return core.Blue
}

// ReadOnly models a read-only interaction with no shared-state side effects.
func (t *TpcwScenario) ReadOnly(idx int) {
	n := t.Nodes[idx]
	n.AddLog(n.ID, "readOnly()", "read-only interaction; no replicated shadow op",
		"readOnly'()", core.Blue)
}

// ── Demo script ───────────────────────────────────────────────────────────────

// RunDemo scales with N sites:
//   - Phase 1: every site adds qty=2 to their local cart.
//   - Phase 2: every site calls doBuyConfirm in order.
//     Early sites take RED (stock above threshold); the site that crosses
//     the threshold takes BLUE restock; later sites may take RED again.
func (t *TpcwScenario) RunDemo() {
	for i := range t.Nodes {
		t.DoCart(i, 2)
	}
	for i := range t.Nodes {
		t.DoBuyConfirm(i)
	}
	for _, n := range t.Nodes {
		n.FlushBlues()
	}
}
