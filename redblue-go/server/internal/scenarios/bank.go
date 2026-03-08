// bank.go — Bank scenario (OSDI'12 RedBlue paper, Figure 4/6).
//
// Operations:
//
//	deposit(amount)     -> deposit'(amount)          [BLUE]  commutative add
//	accrueInterest()    -> accrueinterest'(delta)    [BLUE]  computed delta, commutative add
//	withdraw(amount)    -> withdrawAck'(amount)       [RED]   balance >= amount
//	                    -> withdrawFail'()            [BLUE]  balance < amount (no-op)
//
// Supports N sites. RunDemo distributes operations across all nodes so that
// both RED and BLUE paths are exercised regardless of site count.
package scenarios

import (
	"fmt"
	"math"
	"redblue-go/internal/core"
)

// ── Shadow apply functions ────────────────────────────────────────────────────

func bankAdd(state, payload map[string]interface{}) {
	state["balance"] = state["balance"].(float64) + payload["amount"].(float64)
}

func bankSub(state, payload map[string]interface{}) {
	state["balance"] = state["balance"].(float64) - payload["amount"].(float64)
}

func bankNoop(_, _ map[string]interface{}) {}

// ── Scenario ──────────────────────────────────────────────────────────────────

type BankScenario struct {
	Nodes []*core.ReplicaNode
	Rate  float64
}

// NewBankScenario initialises N replica nodes for the bank scenario.
func NewBankScenario(nodes []*core.ReplicaNode, rate float64) *BankScenario {
	for _, n := range nodes {
		n.State = map[string]interface{}{"balance": 100.0}
		n.RegisterOp("deposit'", bankAdd)
		n.RegisterOp("accrueinterest'", bankAdd)
		n.RegisterOp("withdrawAck'", bankSub)
		n.RegisterOp("withdrawFail'", bankNoop)
	}
	return &BankScenario{Nodes: nodes, Rate: rate}
}

// ── Generators ────────────────────────────────────────────────────────────────

func (b *BankScenario) Deposit(idx int, amount float64) {
	n := b.Nodes[idx]
	shadow := core.ShadowOp{
		Name:    "deposit'",
		Color:   core.Blue,
		Payload: map[string]interface{}{"amount": amount},
		Fn:      bankAdd,
	}
	n.AddLog(n.ID, fmt.Sprintf("deposit(%g)", amount),
		fmt.Sprintf("side-effect free; emit commutative +%g", amount),
		fmt.Sprintf("deposit'(%g)", amount), core.Blue)
	n.ApplyBlue(shadow)
}

func (b *BankScenario) AccrueInterest(idx int) {
	n := b.Nodes[idx]
	bal := n.GetState()["balance"].(float64)
	delta := math.Round(bal*b.Rate*100) / 100
	shadow := core.ShadowOp{
		Name:    "accrueinterest'",
		Color:   core.Blue,
		Payload: map[string]interface{}{"amount": delta},
		Fn:      bankAdd,
	}
	n.AddLog(n.ID, "accrueinterest()",
		fmt.Sprintf("compute delta = %g * %g = %g", bal, b.Rate, delta),
		fmt.Sprintf("accrueinterest'(%g)", delta), core.Blue)
	n.ApplyBlue(shadow)
}

func (b *BankScenario) Withdraw(idx int, amount float64) core.Color {
	n := b.Nodes[idx]
	bal := n.GetState()["balance"].(float64)

	if bal >= amount {
		shadow := core.ShadowOp{
			Name:    "withdrawAck'",
			Color:   core.Red,
			Payload: map[string]interface{}{"amount": amount},
			Fn:      bankSub,
		}
		n.AddLog(n.ID, fmt.Sprintf("withdraw(%g)", amount),
			fmt.Sprintf("balance %g >= %g -> RED path (serialize globally)", bal, amount),
			fmt.Sprintf("withdrawAck'(%g)", amount), core.Red)
		n.ApplyRed(shadow)
		return core.Red
	}

	shadow := core.ShadowOp{
		Name:    "withdrawFail'",
		Color:   core.Blue,
		Payload: map[string]interface{}{},
		Fn:      bankNoop,
	}
	n.AddLog(n.ID, fmt.Sprintf("withdraw(%g)", amount),
		fmt.Sprintf("balance %g < %g -> BLUE no-op", bal, amount),
		"withdrawFail'()", core.Blue)
	n.ApplyBlue(shadow)
	return core.Blue
}

// ── Demo script ───────────────────────────────────────────────────────────────

// RunDemo scales with N sites:
//
//	Phase 1 (BLUE):
//	  site-1: deposit(20)
//	  site-2: accrueInterest()
//	  site-k (k>2): deposit(10*k)
//	  — flush all blues —
//
//	Phase 2 (RED/BLUE mix):
//	  Each site withdraws 60. After each RED withdrawal the balance drops,
//	  so later sites are progressively more likely to hit the BLUE path.
//	  — flush all blues —
//
// With 2 sites this reproduces the OSDI'12 Figure 6 trace (EU=site-1, US=site-2).
func (b *BankScenario) RunDemo() {
	// Phase 1: BLUE deposits / interest
	for i := range b.Nodes {
		switch i {
		case 0:
			b.Deposit(0, 20)
		case 1:
			b.AccrueInterest(1)
		default:
			b.Deposit(i, float64(10*(i+1)))
		}
	}
	for _, n := range b.Nodes {
		n.FlushBlues()
	}

	// Phase 2: each site attempts to withdraw 60
	for i := range b.Nodes {
		b.Withdraw(i, 60)
	}
	for _, n := range b.Nodes {
		n.FlushBlues()
	}
}
