from __future__ import annotations

import argparse

from .scenarios import BankDemo, TpcwDemo


def _stats_from_logs(logs, shadow_prefixes):
    red = 0
    blue = 0
    for log in logs:
        if not any(log.shadow_op.startswith(prefix) for prefix in shadow_prefixes):
            continue
        if log.color.value == "red":
            red += 1
        elif log.color.value == "blue":
            blue += 1
    total = red + blue
    return {
        "red": red,
        "blue": blue,
        "total": total,
        "red_ratio": (red / total) if total else 0.0,
    }


def run_bank() -> None:
    demo = BankDemo()
    demo.run_demo_script()
    print("=== BANK DEMO (paper-aligned shadow ops) ===")
    demo.engine.print_logs()
    print("FINAL:", demo.engine.dump_state())


def run_tpcw() -> None:
    demo = TpcwDemo()
    demo.run_demo_script()
    print("=== TPC-W DEMO (doCart + doBuyConfirm only) ===")
    demo.engine.print_logs()
    print("FINAL:", demo.engine.dump_state())


def run_bank_ratio(ops: int, red_ratio: float, seed: int, show_logs: bool) -> None:
    demo = BankDemo()
    demo.run_ratio_workload(total_shadow_ops=ops, red_ratio=red_ratio, seed=seed)
    stats = _stats_from_logs(
        demo.engine.logs,
        {"deposit'(", "accrueinterest'(", "withdrawAck'(", "withdrawFail'("},
    )
    print("=== BANK RATIO WORKLOAD ===")
    print(f"target red ratio={red_ratio:.2f}, target ops={ops}, seed={seed}")
    print(
        f"actual: red={stats['red']} blue={stats['blue']} total={stats['total']} "
        f"red_ratio={stats['red_ratio']:.2f}"
    )
    print("FINAL:", demo.engine.dump_state())
    if show_logs:
        demo.engine.print_logs()


def run_tpcw_ratio(ops: int, red_ratio: float, seed: int, show_logs: bool) -> None:
    demo = TpcwDemo()
    demo.run_ratio_workload(total_shadow_ops=ops, red_ratio=red_ratio, seed=seed)
    stats = _stats_from_logs(
        demo.engine.logs,
        {"doBuyConfirmDecre'(", "doBuyConfirmIncre'(", "doBuyConfirmFail'("},
    )
    print("=== TPC-W RATIO WORKLOAD ===")
    print(f"target red ratio={red_ratio:.2f}, target ops={ops}, seed={seed}")
    print(
        f"actual checkout shadows: red={stats['red']} blue={stats['blue']} total={stats['total']} "
        f"red_ratio={stats['red_ratio']:.2f}"
    )
    print("FINAL:", demo.engine.dump_state())
    if show_logs:
        demo.engine.print_logs()


def main() -> None:
    parser = argparse.ArgumentParser(
        description="Minimal RedBlue demos aligned with OSDI'12 paper and provided HTML scenarios."
    )
    parser.add_argument(
        "scenario",
        choices=["bank", "tpcw", "all"],
        help="Which demo to run.",
    )
    parser.add_argument(
        "--mode",
        choices=["script", "ratio"],
        default="script",
        help="script: fixed flow; ratio: generate workload with target red/blue ratio.",
    )
    parser.add_argument("--ops", type=int, default=20, help="Operation count for ratio mode.")
    parser.add_argument(
        "--red-ratio",
        type=float,
        default=0.3,
        help="Target red-op ratio in ratio mode (0..1).",
    )
    parser.add_argument("--seed", type=int, default=7, help="Random seed for ratio mode.")
    parser.add_argument(
        "--show-logs",
        action="store_true",
        help="Print detailed logs in ratio mode.",
    )
    args = parser.parse_args()

    if args.mode == "script":
        if args.scenario in ("bank", "all"):
            run_bank()
        if args.scenario in ("tpcw", "all"):
            run_tpcw()
        return

    if args.scenario in ("bank", "all"):
        run_bank_ratio(args.ops, args.red_ratio, args.seed, args.show_logs)
    if args.scenario in ("tpcw", "all"):
        run_tpcw_ratio(args.ops, args.red_ratio, args.seed + 17, args.show_logs)


if __name__ == "__main__":
    main()
