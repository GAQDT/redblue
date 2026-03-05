# RedBlue Consistency Demo (Refactored)

This refactor keeps only two minimal demo scenarios and removes the need to install the old Python package workflow for basic usage.

## Quick Start

From `red-blue-consistency/`:

```bash
make demo-bank
make demo-tpcw
# or run both
make demo

# ratio mode (set red/blue proportion)
make demo-bank-ratio RED_RATIO=0.4 OPS=50
make demo-tpcw-ratio RED_RATIO=0.2 OPS=50
```

No external dependency is required beyond Python 3.

## Red/Blue Ratio Mode

You can generate workloads with different red/blue proportions:

- Bank:
  - `python3 -m demo.main bank --mode ratio --ops 100 --red-ratio 0.3`
- TPC-W:
  - `python3 -m demo.main tpcw --mode ratio --ops 100 --red-ratio 0.1`

The runner prints target ratio and measured ratio.

## What Is Implemented

Only the logic from the two provided HTML demos is implemented:

- `demo_1.html` -> bank scenario
- `demo_2.html` -> TPC-W scenario (`doCart` + `doBuyConfirm` only)

Core implementation lives in:

- `demo/core.py` (minimal RedBlue engine)
- `demo/scenarios.py` (bank + TPC-W generators/shadows)
- `demo/main.py` (CLI runner)

## Paper Alignment (OSDI'12 RedBlue)

### 1) Bank scenario

Implemented exactly with generator/shadow split:

- `deposit(money)` -> `deposit'(money)` (Blue)
- `accrueinterest()` -> `accrueinterest'(delta)` (Blue, `delta=balance*rate`)
- `withdraw(money)` ->
  - `withdrawAck'(money)` (Red)
  - `withdrawFail'()` (Blue no-op)

This follows Figure 4/6 semantics in the paper, including the key point that `withdraw` has two possible shadow operations.

### 2) TPC-W scenario (`doCart` + `doBuyConfirm`)

Implemented path split from Figure 7 and your `demo_2.html`:

- `doCart` -> local/session blue update
- `doBuyConfirm(qty)` generator emits one of:
  - `doBuyConfirmDecre'(qty)` (Red) when projected stock stays above threshold
  - `doBuyConfirmIncre'(delta)` (Blue) when restock path produces positive net increase
  - `doBuyConfirmFail'()` (Blue no-op) when `delta <= 0`

Constants are kept as in your HTML demo:

- threshold: `10`
- restock amount: `21`

## Runtime Model in This Demo

- Blue shadow ops: execute locally first, then asynchronously propagate.
- Red shadow ops: before execution, flush all in-flight blue ops (sync barrier), then serialize globally.

This keeps the demo behavior intuitive and consistent with your HTML scenarios.

## Legacy Code

Original Go/Redis benchmark stack is still present in the repository (`server/`, `rb_client/`, `benchmark/`) but is no longer required for the demo workflow above.
