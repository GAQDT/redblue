# RedBlue-Go

OSDI'12 论文 *Making Geo-Replicated Systems Fast as Possible, Consistent when Necessary* 的 Go 实现。

## 核心概念

RedBlue 一致性将操作分为两类：

| 类型 | 特性 | 复制方式 |
|------|------|----------|
| **BLUE** | 可交换、无全局约束 | 异步广播，最终一致 |
| **RED** | 需全局序列化、保护不变量 | 同步屏障，全副本确认 |

**Generator-Shadow 模式**：Generator 在本地决定操作颜色；Shadow 是实际被复制的幂等操作。

## 快速开始

```bash
# 启动 Web UI
make webui
# 或指定端口
make webui ADDR=:9000
```

访问 http://localhost:8080 即可进行交互式测试。

## 项目结构

```
redblue-go/
├── server/
│   ├── internal/
│   │   ├── core/          # 核心协议实现
│   │   │   ├── types.go   # 时钟、操作类型
│   │   │   └── node.go    # 副本节点、TCP 协议
│   │   └── scenarios/     # Bank 和 TPC-W 场景
│   └── cmd/webui/         # Web 界面
└── Makefile
```

## 两个演示场景

### Bank 场景（论文 Figure 4/6）

| 操作 | Shadow | 颜色 |
|------|--------|------|
| `deposit(amount)` | `deposit'(amount)` | BLUE |
| `accrueInterest()` | `accrueinterest'(delta)` | BLUE |
| `withdraw(amount)` 成功 | `withdrawAck'(amount)` | **RED** |
| `withdraw(amount)` 失败 | `withdrawFail'()` | BLUE |

`withdraw` 必须是 RED：若两个站点同时扣款，余额可能变负。

### TPC-W 场景

| 操作 | Shadow | 颜色 |
|------|--------|------|
| `doCart(qty)` | — | 本地 |
| `doBuyConfirm()` 扣减库存 | `doBuyConfirmDecre'(qty)` | **RED** |
| `doBuyConfirm()` 补货 | `doBuyConfirmIncre'(delta)` | BLUE |

## 协议实现要点

### 时钟结构

```go
type RBClock struct {
    Blue map[string]uint64  // 各站点 shadow 操作计数
    Red  uint64             // 全局 RED 操作序号
}
```

### 交付规则

**BLUE** 操作可交付条件：
- `local.Red >= msg.Red`（未跳过 RED 依赖）
- `local.Blue[sender] == msg.Blue[sender] - 1`（按发送方顺序）
- `local.Blue[z] >= msg.Blue[z]`（其他依赖已满足）

**RED** 操作额外要求：
- `local.Red + 1 == msg.Red`（严格按全局序号）

### RED 全局序列化流程

1. 排空本地 BLUE 发送队列
2. 向所有 Peer 发送 `flush_barrier`
3. 递增本地 Blue 和全局 Red
4. 本地应用 Shadow
5. 向所有 Peer 广播 `apply_red`

### 双连接池设计

- `connPool`：同步 RPC（`flush_barrier`, `apply_red`, `propose_red`）
- `bluePool`：异步 BLUE 发送（独立 goroutine）

分离避免死锁：同步调用持有 `connPool` 锁时，异步发送不会阻塞。

## 与论文原型的差异

| 特性 | 本项目 | 论文 Gemini |
|------|--------|-------------|
| RED 协调 | 中心化 Primary | Token-passing 环形 |
| 传播架构 | 点对点 TCP RPC | Causal Log Gossip |
| 会话一致性 | 无 | 支持 Read-Your-Writes |
| Primary 容错 | 无 | Paxos 选举 |
| 时间戳结构 | 扁平 `map[string]uint64` | 复合 `<<b0..bk-1>, r>` |

主要影响：无法复现论文 Figure 8d 的多峰延迟分布（Token-passing 特有）。

## 参考文献

Li, C., Porto, D., Clement, A., Gehrke, J., Preguiça, N., & Rodrigues, R. (2012).
**Making Geo-Replicated Systems Fast as Possible, Consistent when Necessary.**
*OSDI 2012.*
