"""gen_tpcw_data.py — Generate TPC-W operation data files.

Format (one line per operation):
    cart QTY   add QTY items to local session cart
    buy        doBuyConfirm (may be RED or BLUE at runtime)

Usage:
    python gen_tpcw_data.py
    python gen_tpcw_data.py --ops 50000 --buy 0.4 --out ../../data/tpcw/my.dat
"""
from __future__ import annotations

import argparse
import os
import random


def gen_data(
    n: int,
    buy_prob: float,
    seed: int = 42,
    filepath: str | None = None,
) -> str:
    """Generate n TPC-W operations and write to *filepath*.

    Args:
        n:        Total number of operations.
        buy_prob: Probability of doBuyConfirm (vs doCart).
        seed:     Random seed.
        filepath: Output path; auto-named if None.

    Returns:
        Absolute path of the written file.
    """
    assert 0.0 < buy_prob < 1.0, "buy_prob must be in (0, 1)"

    if filepath is None:
        data_dir = os.path.join(os.path.dirname(__file__), "..", "..", "data", "tpcw")
        os.makedirs(data_dir, exist_ok=True)
        filename = f"tpcw_{n}_{int(buy_prob * 100)}.dat"
        filepath = os.path.join(data_dir, filename)

    os.makedirs(os.path.dirname(os.path.abspath(filepath)), exist_ok=True)

    rng = random.Random(seed)
    counts = {"cart": 0, "buy": 0}

    with open(filepath, "w") as f:
        for _ in range(n):
            if rng.random() < buy_prob:
                f.write("buy\n")
                counts["buy"] += 1
            else:
                qty = rng.randint(1, 5)
                f.write(f"cart {qty}\n")
                counts["cart"] += 1

    print(
        f"  [tpcw] {n:>9,} ops  "
        f"buy={counts['buy']:,}({buy_prob:.0%})  "
        f"cart={counts['cart']:,}  -> {filepath}"
    )
    return filepath


def main() -> None:
    parser = argparse.ArgumentParser(description="Generate TPC-W benchmark data.")
    parser.add_argument("--ops",  type=int,   default=10_000, help="number of operations")
    parser.add_argument("--buy",  type=float, default=0.3,    help="buy probability")
    parser.add_argument("--seed", type=int,   default=42,     help="random seed")
    parser.add_argument("--out",  type=str,   default=None,   help="output file path")
    parser.add_argument(
        "--presets", action="store_true",
        help="ignore other flags; generate the standard preset suite",
    )
    args = parser.parse_args()

    if args.presets:
        print("Generating standard preset suite …")
        presets = [
            (10_000,  0.1),
            (10_000,  0.3),
            (10_000,  0.5),
            (100_000, 0.3),
            (100_000, 0.5),
        ]
        for ops, buy in presets:
            gen_data(ops, buy)
    else:
        gen_data(args.ops, args.buy, args.seed, args.out)


if __name__ == "__main__":
    main()
