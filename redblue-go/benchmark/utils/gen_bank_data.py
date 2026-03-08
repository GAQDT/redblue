"""gen_bank_data.py — Generate bank operation data files.

Format (one line per operation):
    d AMOUNT   deposit
    w AMOUNT   withdraw
    i          accrue interest

Usage:
    python gen_bank_data.py                          # default presets
    python gen_bank_data.py --ops 50000 --w 0.2 --d 0.7 --out ../../data/bank/my.dat
"""
from __future__ import annotations

import argparse
import os
import random


def gen_data(
    n: int,
    w_prob: float,
    d_prob: float,
    seed: int = 42,
    filepath: str | None = None,
) -> str:
    """Generate n bank operations and write to *filepath*.

    Args:
        n:        Total number of operations.
        w_prob:   Probability of withdrawal  (0..1).
        d_prob:   Probability of deposit     (0..1).
        seed:     Random seed for reproducibility.
        filepath: Output path; auto-named if None.

    Returns:
        Absolute path of the written file.
    """
    assert w_prob + d_prob <= 1.0, "w_prob + d_prob must be <= 1"

    if filepath is None:
        data_dir = os.path.join(os.path.dirname(__file__), "..", "..", "data", "bank")
        os.makedirs(data_dir, exist_ok=True)
        filename = f"bank_{n}_{int(w_prob * 100)}_{int(d_prob * 100)}.dat"
        filepath = os.path.join(data_dir, filename)

    os.makedirs(os.path.dirname(os.path.abspath(filepath)), exist_ok=True)

    rng = random.Random(seed)
    counts = {"w": 0, "d": 0, "i": 0}

    with open(filepath, "w") as f:
        for _ in range(n):
            dice = rng.random()
            if dice < w_prob:
                amount = rng.randint(1, 10)
                f.write(f"w {amount}\n")
                counts["w"] += 1
            elif dice < w_prob + d_prob:
                amount = rng.randint(1, 10)
                f.write(f"d {amount}\n")
                counts["d"] += 1
            else:
                f.write("i\n")
                counts["i"] += 1

    print(
        f"  [bank] {n:>9,} ops  "
        f"w={counts['w']:,}({w_prob:.0%})  "
        f"d={counts['d']:,}({d_prob:.0%})  "
        f"i={counts['i']:,}  -> {filepath}"
    )
    return filepath


def main() -> None:
    parser = argparse.ArgumentParser(description="Generate bank benchmark data.")
    parser.add_argument("--ops",  type=int,   default=10_000,  help="number of operations")
    parser.add_argument("--w",    type=float, default=0.1,     help="withdraw probability")
    parser.add_argument("--d",    type=float, default=0.8,     help="deposit probability")
    parser.add_argument("--seed", type=int,   default=42,      help="random seed")
    parser.add_argument("--out",  type=str,   default=None,    help="output file path")
    parser.add_argument(
        "--presets", action="store_true",
        help="ignore other flags; generate the standard preset suite",
    )
    args = parser.parse_args()

    if args.presets:
        print("Generating standard preset suite …")
        presets = [
            (10_000,  0.1, 0.8),
            (10_000,  0.3, 0.6),
            (10_000,  0.5, 0.4),
            (100_000, 0.1, 0.8),
            (100_000, 0.3, 0.6),
            (100_000, 0.5, 0.4),
        ]
        for ops, w, d in presets:
            gen_data(ops, w, d)
    else:
        gen_data(args.ops, args.w, args.d, args.seed, args.out)


if __name__ == "__main__":
    main()
