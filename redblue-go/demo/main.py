"""
main.py — Cross-platform RedBlue consistency demo runner.

Usage:
  python main.py bank         # Bank scenario
  python main.py tpcw         # TPC-W e-commerce scenario
  python main.py all          # Both

No Docker, no Linux-only syscalls. Requires Python 3.8+.
"""
from __future__ import annotations

import argparse
import time

from node import ReplicaNode
from bank import BankScenario
from tpcw import TpcwScenario
from models import Color

# ANSI colours — enable only on platforms/terminals that support them
import sys, os
_USE_COLOR = (
    sys.stdout.isatty()
    and os.name != "nt"           # Windows cmd/PowerShell often garbles ANSI
    or os.environ.get("FORCE_COLOR")
)

def _c(text: str, code: str) -> str:
    return f"\033[{code}m{text}\033[0m" if _USE_COLOR else text

BLUE_FMT = lambda s: _c(s, "34")
RED_FMT  = lambda s: _c(s, "31")
BOLD     = lambda s: _c(s, "1")


# ── Helpers ───────────────────────────────────────────────────────────────────

def make_pair(base_port: int) -> tuple[ReplicaNode, ReplicaNode]:
    """Create two replica nodes (eu/us) with mutual peer connections."""
    eu = ReplicaNode("eu", "127.0.0.1", base_port)
    us = ReplicaNode("us", "127.0.0.1", base_port + 1)
    eu.peers = [("127.0.0.1", base_port + 1)]
    us.peers = [("127.0.0.1", base_port)]
    eu.start()
    us.start()
    time.sleep(0.15)   # wait for servers to bind
    return eu, us


def print_logs(nodes: list[ReplicaNode], title: str) -> None:
    all_logs = []
    for node in nodes:
        all_logs.extend(node.logs)

    width = 64
    print(f"\n{'-' * width}")
    print(BOLD(f"  {title}"))
    print(f"{'-' * width}")

    for i, log in enumerate(all_logs, 1):
        color_tag = (BLUE_FMT("[BLUE]") if log.color == Color.BLUE
                     else RED_FMT("[RED] "))
        print(f"  [{i:02d}] {BOLD(log.site)} | {log.original_op}")
        print(f"       generator : {log.generator_msg}")
        print(f"       shadow    : {log.shadow_name}  {color_tag}")
        print()


def print_states(eu: ReplicaNode, us: ReplicaNode) -> None:
    print(f"  {'EU final state':20s}: {eu.get_state()}")
    print(f"  {'US final state':20s}: {us.get_state()}")
    consistent = eu.get_state() == us.get_state()
    marker = BLUE_FMT("[OK] consistent") if consistent else RED_FMT("[!!] diverged")
    print(f"  Replicas: {marker}")


# ── Runners ───────────────────────────────────────────────────────────────────

def run_bank(base_port: int = 8001) -> None:
    eu, us = make_pair(base_port)
    try:
        scenario = BankScenario(eu, us)
        scenario.run_demo()
        print_logs([eu, us], "BANK DEMO  (OSDI'12 RedBlue, Figure 4/6)")
        print_states(eu, us)
    finally:
        eu.stop()
        us.stop()


def run_tpcw(base_port: int = 8003) -> None:
    eu, us = make_pair(base_port)
    try:
        scenario = TpcwScenario(eu, us)
        scenario.run_demo()
        print_logs([eu, us], "TPC-W DEMO  (doCart + doBuyConfirm)")
        print_states(eu, us)
    finally:
        eu.stop()
        us.stop()


# ── Entry point ───────────────────────────────────────────────────────────────

def main() -> None:
    parser = argparse.ArgumentParser(
        description="Simplified cross-platform RedBlue consistency demo (Python, no Docker)"
    )
    parser.add_argument(
        "scenario",
        choices=["bank", "tpcw", "all"],
        help="Which scenario to run.",
    )
    args = parser.parse_args()

    if args.scenario in ("bank", "all"):
        run_bank()
    if args.scenario in ("tpcw", "all"):
        run_tpcw()


if __name__ == "__main__":
    main()
