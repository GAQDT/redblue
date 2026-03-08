# redblue-go

基于 OSDI'12 论文《Don't Settle for Eventual: Scalable Causal Consistency for Wide-Area Storage with COPS》姊妹工作 **RedBlue Consistency**（Li et al., OSDI'12）的 Go 语言实现与演示框架。

## 核心思想

RedBlue 一致性将分布式操作分为两类：

| 颜色 | 语义 | 复制方式 |
|------|------|----------|
| **BLUE** | 可交换（commutative），无全局约束 | 异步广播，最终收敛 |
| **RED** | 需要全局序列化，涉及不变量保护 | 同步屏障，所有副本确认后才返回 |

**Generator-Shadow 模式**：Generator 在本地运行、读取本地状态、决定 RED/BLUE；Shadow 是实际被复制的幂等操作。

---

## 项目结构

```
redblue-go/
├── server/                  # Go 实现（核心协议 + 演示 + Benchmark）
│   ├── internal/
│   │   ├── core/
│   │   │   ├── types.go     # Color、ShadowOp、ApplyFn 等基础类型
│   │   │   └── node.go      # ReplicaNode：TCP 服务器、持久连接池、RED/BLUE 协议
│   │   └── scenarios/
│   │       ├── bank.go      # Bank 场景（存款/取款/计息）
│   │       └── tpcw.go      # TPC-W 场景（购物车/购买确认）
│   ├── cmd/
│   │   ├── redblue/main.go  # Demo 入口：可视化操作日志与副本状态
│   │   └── bench/main.go    # Benchmark 入口：吞吐量、RED/BLUE 比例、一致性验证
│   └── Dockerfile
│
├── benchmark/               # Python 数据生成工具
│   ├── cli.py               # 统一入口
│   └── utils/
│       ├── gen_bank_data.py  # 生成 bank 操作序列
│       └── gen_tpcw_data.py  # 生成 tpcw 操作序列
│
├── data/                    # 生成的数据文件（.dat）
│   ├── bank/                # bank_<ops>_<w%>_<d%>.dat
│   └── tpcw/                # tpcw_<ops>_<buy%>.dat
│
├── demo/                    # Python 纯演示（无需 Go）
├── rb_client/               # Python 客户端库
├── docker-compose.yml
└── Makefile
```

---

## 数据文件命名规则

### Bank 场景
```
bank_{ops}_{w}_{d}.dat
```
- `ops`：总操作数
- `w`：取款（withdraw）概率 × 100，如 `10` 表示 10%
- `d`：存款（deposit）概率 × 100，如 `80` 表示 80%
- 剩余概率为计息（accrueInterest），如上例为 10%

示例：`bank_10000_10_80.dat` = 10000 次操作，10% 取款 / 80% 存款 / 10% 计息

### TPC-W 场景
```
tpcw_{ops}_{buy}.dat
```
- `ops`：总操作数
- `buy`：购买确认（doBuyConfirm）概率 × 100
- 剩余概率为加入购物车（doCart）

示例：`tpcw_10000_30.dat` = 10000 次操作，30% 购买 / 70% 加入购物车

---

## 快速开始

### 环境要求
- Go 1.21+
- Python 3.10+（仅数据生成和 demo 需要）

### 1. 编译

```bash
cd server
go build -o ./bin/redblue ./cmd/redblue
```

或直接：
```bash
make build
```

### 2. 运行协议演示

演示会逐步打印每个操作的 Generator 决策过程（为何是 RED/BLUE）和最终各副本状态。

```bash
# 2 个站点，运行 bank + tpcw 两个场景
make demo

# 或手动指定站点数
./server/bin/redblue --sites 3 all
./server/bin/redblue --sites 4 bank
./server/bin/redblue --sites 2 tpcw
```

### 3. 生成 Benchmark 数据

```bash
cd benchmark

# 生成单个文件
python cli.py gen bank --ops 10000 --w 0.1 --d 0.8
python cli.py gen tpcw --ops 10000 --buy 0.3

# 生成完整预设套件（多种参数组合）
python cli.py gen presets
```

生成的文件保存在 `data/bank/` 和 `data/tpcw/`。

### 4. 运行 Benchmark

**快速内存测试**（不需要数据文件，适合快速验证）：
```bash
cd server
go run ./cmd/bench fast --scenario all --sites 3 --iters 200
```

**文件驱动测试**（使用真实操作序列）：
```bash
cd server
go run ./cmd/bench bank --data ../data/bank/bank_10000_10_80.dat --sites 3
go run ./cmd/bench tpcw --data ../data/tpcw/tpcw_10000_30.dat   --sites 3
```

**`--port` 参数（端口冲突时使用）：**

Benchmark 各子命令会在本机启动内部 TCP 集群，默认使用以下基础端口：

| 子命令 | 默认基础端口 | 占用范围（5 个节点时） |
|--------|:-----------:|:---------------------:|
| `bank`（文件驱动） | 9100 | 9100–9104 |
| `tpcw`（文件驱动） | 9250 | 9250–9254 |
| `fast bank`        | 9300 | 9300–9304 |
| `fast tpcw`        | 9450 | 9450–9454 |

> **Windows 注意**：Hyper-V / WSL2 会动态排除部分端口段（可用 `netsh interface ipv4 show excludedportrange protocol=tcp` 查看）。上述默认端口经验证均不在常见排除区间（9135–9234、9350–9449）内。若仍遇到 `bind: permission denied`，可用 `--port` 手动指定：
>
> ```bash
> go run ./cmd/bench bank --data ... --sites 3 --port 10100
> go run ./cmd/bench tpcw --data ... --sites 3 --port 10250
> go run ./cmd/bench fast --scenario all --sites 3 --port 10300
> ```

输出示例：
```
--------------------------------------------------------
  Scenario  : bank (3 sites)
  Data file : ../data/bank/bank_10000_10_80.dat
  Total ops : 10000
  RED ops   : 985  (9.8%)
  BLUE ops  : 9015  (90.1%)
  Elapsed   : 780ms
  Throughput: 12825 ops/sec
  Final states:
    US-East     : {balance:...}
    US-West     : {balance:...}
    Ireland     : {balance:...}
  Replicas  : [OK] consistent
--------------------------------------------------------
```

### 5. 交互式 Web UI

Web UI 提供图形化的参数配置与实时指标展示，无需手写命令行。

**启动：**
```bash
make webui
make webui ADDR=:9000
# 或等价地：
cd server && go run ./cmd/webui
cd server && go run ./cmd/webui --addr :9000
```

默认监听 `http://localhost:8080`。可用 `--addr` 指定端口或地址，例如：

- `--addr :9000`
- `--addr 9000`
- `--addr 127.0.0.1:9000`

**操作流程：**

1. **选择场景**：顶部切换 `Bank 场景` / `TPC-W 场景`。
2. **配置参数**（左侧滑块）：

   | 参数 | 场景 | 说明 |
   |------|------|------|
   | 副本站点数 (Sites) | 通用 | 2–5 个分布式节点并发运行 |
   | 操作数量 (Ops) | 通用 | 100–20,000 次操作 |
   | 取款概率 Withdraw | Bank | RED 操作触发频率 |
   | 存款概率 Deposit | Bank | BLUE 操作触发频率 |
   | 利率 Rate | Bank | `accrueInterest` 按此利率计算利息 delta |
   | 计息概率 Interest | Bank | 自动由余量决定（= 100% − W − D） |
   | 购买概率 Buy | TPC-W | RED 操作（`doBuyConfirm`）触发频率 |
   | 库存阈值 Threshold | TPC-W | 低于此值触发补货 |
   | 补货量 Restock | TPC-W | 补货时增加的库存量 |

3. **点击”运行论文图 8a / 8b（各地理站点延迟）”**：后端启动真实 Go 节点集群，完成所有操作后返回结果。

**展示指标（右侧结果面板）：**

| 指标区域 | 具体内容 |
|----------|----------|
| **概要统计卡片** | 总操作数 / 吞吐量（ops/sec）/ 总耗时（ms） |
| **RED/BLUE 分布** | 环形图 + 各色计数；RED 为同步全局序列化操作，BLUE 为异步最终一致操作 |
| **副本一致性徽章** | 所有副本状态一致 / 副本状态不一致，直接验证协议正确性 |
| **各站点延迟柱状图** | 5 个地理位置客户端各自的 RED / BLUE 平均延迟（ms）；悬停任意列即弹出精确数值 |
| **各副本最终状态** | 实际运行副本的键值状态（如 `{balance: 1234.56}` 或 `{stock: 87.00}`），用等宽字体对比差异 |

> **提示**：可多次点击运行，每次使用随机种子，结果区域自动刷新。

#### 5.1 论文图 8a / 8b 复现（各地理站点延迟 vs 副本数）

“运行论文图 8a / 8b” 按钮即对应论文 Figure 8 前两个子图：

- **Figure 8a（Bank）/ 8b（TPC-W）**：X 轴为副本站点数（2–5），Y 轴为各地理位置客户端的平均延迟。在 Web UI 中调节 **Sites 滑块**，每次运行对应论文 X 轴上的一个数据点。

**5 个固定地理客户端位置（无论副本数多少始终全部显示）：**

| 序号 | 客户端位置 | 对应论文站点 |
|:---:|-----------|------------|
| 0 | US-East | Site 1（同时也是副本） |
| 1 | US-West | Site 2 |
| 2 | Ireland | Site 3 |
| 3 | Brazil | Site 4 |
| 4 | Singapore | Site 5 |

副本站点按上表顺序依次增加（2-site = US-East + US-West，3-site 再加 Ireland，以此类推）。

**延迟模型（基于论文 Table 3）：**

```
端到端延迟 = 2 × client→最近副本单向RTT + 副本侧处理延迟
```

- 客户端连接最近的副本（最小 RTT），若客户端本地有副本则 RTT = 0；
- 副本侧 BLUE 延迟固定 5ms（本地提交）；
- 副本侧 RED 延迟 = 10ms + 该副本到所有其他副本中最大单向 RTT（同步屏障等待）；
- 延迟直接叠加至记录值，不使用 `time.Sleep`，benchmark 以全速运行。

论文 Table 3 站点间 RTT 矩阵（单位 ms）：

|          | US-East | US-West | Ireland | Brazil | Singapore |
|----------|:-------:|:-------:|:-------:|:------:|:---------:|
| US-East  | 0       | 80      | 87      | 118    | 253       |
| US-West  | 80      | 0       | 149     | 173    | 168       |
| Ireland  | 87      | 149     | 0       | 176    | 229       |
| Brazil   | 118     | 173     | 176     | 0      | 352       |
| Singapore| 253     | 168     | 229     | 352    | 0         |

#### 5.2 论文图 8c / 8d 复现实验（Singapore 用户延迟 CDF）

Web UI 左侧新增按钮：`运行论文图 8c / 8d（Singapore 用户延迟 CDF）`。
点击后输出两张 **延迟累积分布函数（CDF）** 图，对应论文 Figure 8 的后两个子图：

- **Figure 8c**：Singapore 用户的 **BLUE** 操作延迟 CDF，X 轴为延迟（ms，对数刻度），Y 轴为累积概率。
- **Figure 8d**：Singapore 用户的 **RED** 操作延迟 CDF，同轴配置，X 轴延伸至更高延迟。

每张图包含 4 条曲线，分别对应副本站点数为 2/3/4/5 的配置。

**实验方法：**

- 客户端位置固定为 Singapore，副本站点按 Table 3 顺序依次增加（US-East → US-West → Ireland → Brazil → Singapore）；
- 每种配置真实启动 Go 节点集群，执行 300 次 Bank 场景操作；
- 端到端延迟 = 实际协议耗时 + 模拟客户端往返 RTT（基于论文 Table 3）+ ±15% 高斯抖动；
- 前端将样本排序后直接计算 CDF 并渲染。

**各配置下 Singapore 用户的预期延迟（Table 3 推算）：**

| 副本数 | Singapore 最近副本 | 客户端往返 RTT | BLUE 基础延迟 | RED 基础延迟 |
|:---:|---|:---:|:---:|:---:|
| 2-site | US-West（168ms） | 336ms | ~341ms | ~426ms |
| 3-site | US-West（168ms） | 336ms | ~341ms | ~495ms |
| 4-site | US-West（168ms） | 336ms | ~341ms | ~519ms |
| 5-site | Singapore（0ms） | 0ms | **~5ms** | **~362ms** |

后端终端打印每种配置的平均延迟，格式如下：

```
[paper8cd] 2-site  nearest=US-West clientRTT=336ms  blue_avg=341.2ms  red_avg=426.8ms
[paper8cd] 5-site  nearest=Singapore clientRTT=0ms   blue_avg=5.1ms    red_avg=362.4ms
```

**与论文原图的差异及原因：**

论文 Figure 8d（RED CDF）在 2~4-site 配置下呈现明显的**多峰（multi-modal）分布**——部分请求延迟极短，另一些高达数秒。本实现无法复现这一分布，原因如下：

论文采用的 RED 协调机制是 **Token-passing 环形（Ring-based token）**：任意时刻全局只有一个站点持有 token，持有者才能执行 RED 操作；其他站点需等待 token 沿环传递到来。当 Singapore 不在副本集合中时，最近副本（US-West）不一定持有 token，可能需要等 token 绕环一圈（最长数秒），导致延迟分布出现两个峰值：

- **快速峰**：US-West 恰好持有 token，立即执行；
- **慢速峰**：US-West 等待 token 到来，延迟为 token 环绕时间（可达 4+ 秒）。

本项目实现的 RED 协调机制是 **全局同步屏障（Global barrier）**：发起节点向所有 peer 依次发送 `flush_barrier` 和 `apply_red` 并等待确认，延迟仅由网络 RTT 决定，不存在 token 等待时间。因此每次 RED 操作的延迟是确定性的（仅有 ±15% 高斯抖动），CDF 呈平滑的 S 形单峰曲线，无法出现多峰现象。

#### 5.3 论文图 9 / 11 / 12 复现实验（Throughput vs Latency）

Web UI 左侧新增按钮：`运行论文图 9 / 11 / 12 曲线`。
点击后会输出三张 **Throughput vs Latency** 曲线图，实验方法与论文一致：

- 通过提高每用户 `outstanding requests`（并发在途请求数）来增加 offered load；
- 每个曲线点对应一个 outstanding 值（默认：2 / 4 / 8 / 12）；
- 横轴为吞吐（request/s），纵轴为平均延迟（ms）。

为避免浏览器看起来"卡住"，按钮默认使用快速调试模式（2 / 4 两个曲线点）。
若需更接近完整曲线，可勾选"严格模式（更慢，更多曲线点）"。

后端会在终端打印阶段日志：

- `[paper] request begin ...`
- `[paper] figure9/11/12 ... done in ...`
- `[paper] request end ...`

映射关系（按本项目仅含 Bank/TPC-W 的范围）：

- **Figure 9（Bank 微基准）**：固定 2-site，对比 `100Blue/0Red`、`70Blue/30Red`、`0Blue/100Red` 三条曲线。
- **Figure 11（TPC-W 子图）**：使用 TPC-W `shopping mix`（buy=20%），对比 `2-site` 到 `5-site` 曲线。
  说明：论文中的 `1-site original` 与本项目实现不等价，故不纳入；论文 Figure 11 另一半 RUBiS bidding 也不在本仓库范围内。
- **Figure 12（TPC-W mixes）**：固定 2-site，对比 `browsing (5% buy)`、`shopping (20% buy)`、`ordering (50% buy)` 三条曲线。

延迟建模说明（用于避免本地 loopback 的"过于理想化"结果）：

- 站点映射为 `US-East / US-West / Ireland / Brazil / Singapore`，根据统一传播速度与链路带宽估算网络时延。
- RED / BLUE 请求设置不同处理时延（RED 更高），近似不同请求类型的开销差异。
- 延迟通过 `GetOperationLatencyMs` 函数计算，包含队列因子（outstanding 越高、延迟越大），不使用 `time.Sleep`。

---

### 6. Docker 运行

```bash
make docker-demo    # 运行 bank + tpcw
make docker-bank    # 只运行 bank
make docker-tpcw    # 只运行 tpcw
make docker-clean   # 清理容器
```

### 7. Python 纯演示（无需 Go）

```bash
cd demo
python main.py all      # bank + tpcw
python main.py bank
python main.py tpcw
```

---

## 两个场景详解

### Bank 场景（论文 Figure 4/6）

模拟银行账户，展示不变量保护（余额不为负）。

| 操作 | Generator 决策 | Shadow（复制单元） | 颜色 |
|------|---------------|-------------------|------|
| `deposit(amount)` | 无条件加钱，可交换 | `deposit'(amount)` | BLUE |
| `accrueInterest()` | 读本地余额计算利息 delta | `accrueinterest'(delta)` | BLUE |
| `withdraw(amount)` | 余额 ≥ amount → 扣款 | `withdrawAck'(amount)` | **RED** |
| `withdraw(amount)` | 余额 < amount → 失败 | `withdrawFail'()` | BLUE |

`withdraw` 必须是 RED：若两个站点同时检测到余额充足并扣款，会导致余额变负。

### TPC-W 场景

模拟电商库存管理，展示库存阈值保护。

| 操作 | Generator 决策 | Shadow | 颜色 |
|------|---------------|--------|------|
| `doCart(qty)` | 本地购物车更新，不复制 | — | 本地 |
| `doBuyConfirm()` | 预计库存 ≥ 阈值 → 扣减 | `doBuyConfirmDecre'(qty)` | **RED** |
| `doBuyConfirm()` | 预计库存 < 阈值，可补货 | `doBuyConfirmIncre'(delta)` | BLUE |
| `doBuyConfirm()` | 无法保证不变量 | `doBuyConfirmFail'()` | BLUE |

---

## 关键参数

| 参数 | 含义 | 默认值 |
|------|------|--------|
| `--sites N` | 副本站点数（≥ 2） | 2 |
| `--iters N` | fast 模式迭代次数 | 200 |
| `--scenario` | `bank` / `tpcw` / `all` | all |
| `--data PATH` | 数据文件路径 | 必填 |
| `--w PROB` | bank 取款概率 | 0.1 |
| `--d PROB` | bank 存款概率 | 0.8 |
| `--buy PROB` | tpcw 购买概率 | 0.3 |
| `--seed N` | 随机种子（保证可复现） | 42 |

---

## 实现细节

### 持久连接池

每个节点对每个 Peer 维护一条长连接（`peerConn`），避免 per-call TCP 握手。连接断开后自动重拨。

### RED 操作的同步确认

`ApplyRed` 分四步执行，每步对所有 Peer 重试最多 3 次（指数退避）：

1. 排空自身的 BLUE 发送队列
2. 向所有 Peer 发送 `flush_barrier`（等待其也排空）
3. 在本地应用 shadow op
4. 向所有 Peer 发送 `apply_red` **并等待确认**

步骤 4 的确认机制保证了大数据集下副本不会因偶发 RPC 失败而出现状态分歧。

---

## 参考文献

Li, C., Porto, D., Clement, A., Gehrke, J., Preguiça, N., & Rodrigues, R. (2012).
**Making Geo-Replicated Systems Fast as Possible, Consistent when Necessary.**
*OSDI 2012.*
