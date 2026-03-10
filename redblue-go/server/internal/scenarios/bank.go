// bank.go

package scenarios

import (
	"fmt"
	"math"
	"redblue-go/internal/core"
)

func bankAdd(state, payload map[string]interface{}) {
	state["balance"] = state["balance"].(float64) + payload["amount"].(float64)
}

func bankSub(state, payload map[string]interface{}) {
	state["balance"] = state["balance"].(float64) - payload["amount"].(float64)
}

func bankNoop(_, _ map[string]interface{}) {}

type BankScenario struct {
	Nodes []*core.ReplicaNode
	Rate  float64
}

// initialises N replica nodes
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

	// Generator: 立即基于本地状态做决策，不等待蓝操作同步
	// 红操作（如果需要）会在 shadow operation 阶段等待蓝操作完成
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

func (b *BankScenario) RunDemo() {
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

	for i := range b.Nodes {
		b.Withdraw(i, 60)
	}
	for _, n := range b.Nodes {
		n.FlushBlues()
	}
}
