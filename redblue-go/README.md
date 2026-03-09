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

## 双分量时钟与交付规则

本项目当前在 `server/internal/core` 中实现了 Gemini 风格的双分量逻辑时钟：

- `RBClock = <Blue, Red>`
- `Blue`：`map[siteID]uint64`，表示每个站点本地发起的 shadow 操作计数
- `Red`：`uint64`，表示全局 red shadow 操作序号

对应代码：

- `RBClock` 定义与时钟操作：`server/internal/core/types.go`
- 消息携带时钟与颜色：`server/internal/core/node.go` 的 `Message`
- 本地时钟推进与远端交付：`ApplyBlue` / `runRedProtocol` / `canDeliver` / `tryApplyPending`

### 1. 本地时间戳分配规则

#### BLUE shadow 操作

在 `ApplyBlue` 中：

1. `Blue[self] += 1`
2. `Red` 保持不变
3. 将完整 `<Blue, Red>` 随 `apply_blue` 消息异步广播

这与论文“blue 只推进蓝分量，不推进全局 red 序号”的核心语义一致。

#### RED shadow 操作

在 `runRedProtocol`（primary 串行）中：

1. 先做 `flush_barrier`，等待当前轮前的蓝复制稳定
2. `Blue[self] += 1`
3. `Red += 1`
4. 将完整 `<Blue, Red>` 随 `apply_red` 消息广播

这对应论文中 red 操作进入全局序列时必须获得递增 red 序号的语义。

### 2. 远端交付（delivery）规则

远端收到 `apply_blue`/`apply_red` 后先进入 `pending` 缓冲，只有满足 `canDeliver` 才应用：

#### BLUE 交付条件

- `local.Red >= msg.Red`（不能跳过所依赖的 red 历史）
- `local.Blue[sender] == msg.Blue[sender] - 1`（发送方按序）
- 对所有 `z != sender`：`local.Blue[z] >= msg.Blue[z]`（其它因果依赖已满足）

#### RED 交付条件

- `local.Red + 1 == msg.Red`（red 必须按全局 red 序号逐个交付）
- `local.Blue[sender] == msg.Blue[sender] - 1`
- 对所有 `z != sender`：`local.Blue[z] >= msg.Blue[z]`

一旦交付成功，`tryApplyPending` 使用 `MergeMax` 做 `localClock = max(localClock, msgClock)`。

### 3. 与论文匹配程度（当前状态）

下表给出当前实现与 OSDI'12 RedBlue/Gemini 描述的对应关系：

| 能力 | 当前实现 | 匹配度 |
|------|----------|--------|
| 双分量时钟 `<b0..bk-1, r>` | 已实现 `RBClock{Blue, Red}` | 高 |
| red 的全局递增序号语义 | 已实现（在 primary 上 `Red++`） | 中-高 |
| red 交付全序（按 `r`） | 已实现（`local.Red+1==msg.Red`） | 高 |
| blue 对 red 的依赖约束 | 已实现（`local.Red>=msg.Red`） | 高 |
| 远端应用后的时钟 max 合并 | 已实现（`MergeMax`） | 中 |
| 论文中的对象级时间戳重标记（entry-wise max with touched objects） | 未实现 | 低 |
| OCC coherence/causality 检查（基于读写集） | 未实现 | 低 |
| token-passing red epoch（多协调器轮转） | 未实现（采用固定 primary） | 中 |

### 4. 结论

当前版本已经从“单向量时钟因果广播”升级为“RedBlue 双分量时钟 + red 全序交付”，在核心时钟语义上明显更接近论文。

但它仍是一个工程化简化版 Gemini：尚未引入对象级依赖捕获与 OCC 检查，因此“论文 6.1 节的完整 timestamping/coherence 机制”仍未完全对齐。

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
│   │   ├── bench/main.go    # Benchmark 入口：吞吐量、RED/BLUE 比例、一致性验证
│   │   └── webui/           # Web UI 服务
│   │       ├── main.go      # HTTP 后端：/api/run、/api/paper、/api/paper8cd
│   │       └── web/
│   │           └── index.html  # 单页前端：参数配置、图表渲染（Chart.js）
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
make webui ADDR:=9000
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
   | 随机种子 Seed | 通用 | `0` = 每次使用 `time.Now().UnixNano()` 随机种子；正整数 = 固定种子，结果可复现 |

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

### 1. 持久连接池（双池架构）

每个节点对每个 Peer 维护两套独立的长连接池，避免 per-call TCP 握手，并从结构上消除死锁：

| 连接池 | 字段 | 使用方 | 用途 |
|--------|------|--------|------|
| `connPool` | `poolMu` 保护 | 同步协议调用 | `flush_barrier` / `propose_red` / `apply_red` |
| `bluePool` | `bluePoolMu` 保护 | `blueWorker` goroutine（独占） | 异步 `apply_blue` 发送 |

**为何需要双池？**

在单连接池架构下存在死锁：
1. 非 primary 节点调用 `ApplyRed`，持有 `connPool[primary].mu` 等待 `propose_red` 返回；
2. 同节点的 `blueWorker` goroutine 需要 `connPool[primary].mu` 来发送 `apply_blue`；
3. Primary 的 `flush_barrier` 等待非 primary 节点的 `blueWg`，而 `blueWg` 因步骤 2 无法归零；
4. 形成完整环形依赖 → 死锁。

双池将同步调用与异步发送的连接彻底分离，从根本上打断该环形依赖。

### 2. 向量时钟与因果序保证

每个节点维护向量时钟 `VectorClock`（`map[string]uint64`），在发送任何操作时附带当前时钟快照：

```
ApplyBlue → 递增本地 VC → 附带 VC 广播给所有 Peer
runRedProtocol → 递增本地 VC → 附带 VC 广播 apply_red 给所有 Peer
```

**因果交付条件**（`canDeliver`）：

```
localVC[senderID] == msgVC[senderID] - 1    // 这是期望的下一条消息
localVC[z]        >= msgVC[z]  for all z≠sender  // 发送方在发送时已观察到的所有其他操作均已到达
```

不满足条件的消息进入 `pending` 缓冲区（`pendingBlue` 结构），`tryApplyPending()` 在每次本地 VC 推进后循环重试，直至所有可交付的消息都被应用。

**与论文 Gemini 向量时钟的主要区别**详见下方"与 Gemini 系统的对比 §差异七"。

### 3. PRIMARY 基全局序列化

RED 操作的全局序列化流程：

```
非 Primary 节点发起 RED 操作
    → propose_red (同步) → Primary
        → Primary 的 runRedProtocol():
            1. redMu.Lock()          // 集群级序列化点
            2. blueWg.Wait()         // 排空自身 BLUE 发送队列
            3. flush_barrier → 所有 Peer（等待各 Peer 也排空）
            4. 递增本地 VC，本地应用 shadow op
            5. apply_red (含 VC) → 所有 Peer（进入因果交付缓冲区）
        → propose_red 返回
```

`redMu` 是 Primary 上的全局互斥锁，任意时刻只有一个 RED 操作轮次在执行，保证全序。

### 4. 连接重试与健壮性

所有 RPC（`rpcWithRetry`）在首次失败后自动断线重连重试，最多 3 次，采用指数退避（100 ms → 200 ms → 400 ms）。重试覆盖网络瞬断、对端端口未就绪等常见场景。

---

## 与 Gemini 系统的对比

Gemini 是论文 Li et al., OSDI'12 描述的原型系统。本项目实现了论文核心协议的主要机制，但在工程架构和部分高级特性上与 Gemini 存在以下差异：

### 差异一：RED 操作协调机制

| 维度 | 本项目 | Gemini |
|------|--------|--------|
| 机制 | **中心化 Primary** | **Token-passing 环形（Ring-based token）** |
| 全序保证 | Primary 的 `redMu` 作为全局序列化点 | 持有 token 的站点才能执行 RED，token 沿环顺序传递 |
| 延迟特征 | 确定性（仅网络 RTT 决定），单峰分布 | 双峰分布：持有 token 时极快；等待 token 时可达数秒（绕环一圈） |
| 瓶颈 | Primary 是单点瓶颈 | Token 环绕时间随站点数线性增长 |

**影响**：Gemini 的 Figure 8d（RED 延迟 CDF）在 2~4-site 配置下呈现明显多峰分布，本项目无法复现，根本原因即此差异。

### 差异二：复制传播架构

| 维度 | 本项目 | Gemini |
|------|--------|--------|
| 机制 | **直连 TCP RPC（点对点）** | **基于 Causal Log 的 Gossip 广播** |
| 传播方式 | 发起节点直接向每个 Peer 发送 RPC | 各站点维护有序因果日志，站点间互相拉取/推送日志片段 |
| 带宽效率 | O(N) 个独立连接，每次广播 N-1 条消息 | Gossip 可合并批量传播，减少冗余 |
| 因果序保证 | 向量时钟附于每条消息，接收端排队 | 日志本身有序，直接保证因果序 |

### 差异三：会话一致性（Read-Your-Writes）

| 维度 | 本项目 | Gemini |
|------|--------|--------|
| 支持 | **不支持** | **支持（Session Consistency）** |
| 说明 | 操作直接作用于全局状态，无客户端会话概念 | 每个客户端维护会话向量时钟，确保"读己之写"（RYW）——客户端一定能观察到自己发起的所有操作 |

### 差异四：Primary 容错

| 维度 | 本项目 | Gemini |
|------|--------|--------|
| Primary 故障 | **单点故障，无自动恢复** | **通过 Paxos 进行 Primary 选举与故障切换** |
| 影响 | Primary 宕机后 RED 操作全部阻塞 | Paxos 在多数派存活时自动切换新 Primary |

### 差异五：多客户端并发

| 维度 | 本项目 | Gemini |
|------|--------|--------|
| 并发客户端 | Benchmark 以"虚拟 worker"模拟，共享节点状态 | 支持真实多客户端并发，各客户端持有独立会话 VC |

### 差异六：向量时钟结构

论文 Section 6.1 将 Gemini 的因果时间戳定义为复合结构：

```
<<b0, b1, ..., b_{k-1}>, r>
```

- `bi`：站点 `i` 已执行的 shadow op 总数（per-site 计数）
- `r`：全局 RED 操作总序号（由 token-passing 环统一维护）

| 维度 | 本项目 | Gemini |
|------|--------|--------|
| 时间戳结构 | 扁平 `map[string]uint64`，每站点一个统一计数器，RED/BLUE 共用 | 复合结构 `<<b0,...,b_{k-1}>, r>`：per-site BLUE shadow 计数 + 独立全局 RED 计数器 |
| RED 全序编码 | 不在时间戳中，由 Primary 的 `redMu` 在运行时保证，其他节点无法从时间戳读出 RED 序号 | `r` 字段直接记录全局 RED 序号，时间戳本身即可表达"已观察到多少次全局 RED" |
| 操作粒度 | per-message（每条消息附带 VC 快照，接收端按消息粒度排队） | per-data-item（每个数据项维护独立时间戳，客户端可按数据项粒度判断新鲜度） |
| 因果依赖检查 | 接收端统一 `canDeliver()` 比较 VC，等待所有前驱 | Causal Log 有序追加，日志本身保证因果序，无需额外等待队列 |
| 客户端会话 VC | 无（无客户端会话概念，无 Read-Your-Writes） | 客户端 proxy 维护独立会话 VC，在切换副本时携带 VC 确保 RYW |
| 并发控制（OCC） | 直接读写本地 `State`，无私有草稿 | 客户端在私有 scratchpad 上执行 generator，提交时由协调者验证不变量 |

**关键影响**：Gemini 的复合时间戳使得"已应用 N 次全局 RED"这一信息可以直接从时间戳读取，便于跨副本比较；本项目的扁平 VC 只能表达因果前驱关系，RED 的全序是隐式的（由 Primary `redMu` 保证），不可从 VC 直接推断。

### 差异七：outstanding 曲线点配置

论文实验通过调节"每用户在途请求数（outstanding requests）"驱动不同负载等级。本项目当前配置（Web UI "严格模式"开关可切换）：

| 模式 | Outstanding 值 |
|------|----------------|
| 快速模式（Quick） | 2, 4 |
| 严格模式（Full） | 1, 2, 4, 8 |

论文原文使用更多曲线点以使曲线更平滑，本项目为保证实验时间可控而裁剪。

### 总结

```
已实现：
  ✓ Generator-Shadow 模式（RED/BLUE 操作分类与复制）
  ✓ 扁平向量时钟因果序交付（per-message VC + canDeliver + pending 缓冲）
  ✓ Primary 基全局序列化（RED 全序，redMu + flush_barrier）
  ✓ 异步 BLUE 广播（最终一致性）
  ✓ 双连接池架构（消除同步/异步 RPC 死锁）
  ✓ Bank / TPC-W 两个场景
  ✓ 论文 Table 3 延迟模型复现（Figure 8a/8b/8c/8d、9、11、12）
  ✓ Web UI：参数配置、随机种子控制、图表渲染（Chart.js）

未实现（与 Gemini 原型的差距）：
  ✗ 复合时间戳 <<per-site vector>, r>（RED 全序不编码在 VC 中）
  ✗ Token-passing 环形 RED 协调（多峰延迟分布）
  ✗ Log-based Gossip 复制架构（per-data-item 时间戳）
  ✗ 会话一致性 / Read-Your-Writes（无客户端 proxy 会话 VC）
  ✗ OCC 私有 scratchpad + 不变量验证
  ✗ Paxos Primary 选举与故障切换
```

---

## 参考文献

Li, C., Porto, D., Clement, A., Gehrke, J., Preguiça, N., & Rodrigues, R. (2012).
**Making Geo-Replicated Systems Fast as Possible, Consistent when Necessary.**
*OSDI 2012.*
