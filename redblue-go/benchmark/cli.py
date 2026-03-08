"""cli.py — Data generation CLI for redblue-go benchmarks.

Usage:
    python cli.py gen bank [options]
    python cli.py gen tpcw [options]
    python cli.py gen all  [options]   # generate both with default settings
    python cli.py gen presets          # generate the full preset suite

Examples:
    python cli.py gen bank --ops 50000 --w 0.2 --d 0.7
    python cli.py gen tpcw --ops 50000 --buy 0.4
    python cli.py gen all
    python cli.py gen presets
"""
from __future__ import annotations

import argparse
import sys

from utils.gen_bank_data import gen_data as gen_bank
from utils.gen_tpcw_data import gen_data as gen_tpcw


def cmd_gen(args: argparse.Namespace) -> None:
    target = args.target

    if target == "presets":
        print("=== Generating full preset suite ===")
        print("Bank presets:")
        for ops, w, d in [(10_000, 0.1, 0.8), (10_000, 0.3, 0.6), (10_000, 0.5, 0.4),
                          (100_000, 0.1, 0.8), (100_000, 0.3, 0.6), (100_000, 0.5, 0.4)]:
            gen_bank(ops, w, d)
        print("TPC-W presets:")
        for ops, buy in [(10_000, 0.1), (10_000, 0.3), (10_000, 0.5),
                         (100_000, 0.3), (100_000, 0.5)]:
            gen_tpcw(ops, buy)
        return

    if target in ("bank", "all"):
        gen_bank(args.ops, args.w, args.d, args.seed, args.out_bank)

    if target in ("tpcw", "all"):
        gen_tpcw(args.ops, args.buy, args.seed, args.out_tpcw)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="cli.py",
        description="RedBlue-Go benchmark data generator",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    # ── gen ──────────────────────────────────────────────────────────────────
    gen_p = sub.add_parser("gen", help="generate data files")
    gen_p.add_argument(
        "target",
        choices=["bank", "tpcw", "all", "presets"],
        help="which scenario to generate (presets: full suite, no other flags needed)",
    )
    gen_p.add_argument("--ops",      type=int,   default=10_000, help="number of operations (default 10000)")
    gen_p.add_argument("--w",        type=float, default=0.1,    help="bank withdraw probability (default 0.1)")
    gen_p.add_argument("--d",        type=float, default=0.8,    help="bank deposit probability  (default 0.8)")
    gen_p.add_argument("--buy",      type=float, default=0.3,    help="tpcw buy probability      (default 0.3)")
    gen_p.add_argument("--seed",     type=int,   default=42,     help="random seed               (default 42)")
    gen_p.add_argument("--out-bank", type=str,   default=None,   help="override bank output path")
    gen_p.add_argument("--out-tpcw", type=str,   default=None,   help="override tpcw output path")

    return parser


def main() -> None:
    parser = build_parser()
    args = parser.parse_args()

    if args.command == "gen":
        cmd_gen(args)
    else:
        parser.print_help()
        sys.exit(1)


if __name__ == "__main__":
    main()
