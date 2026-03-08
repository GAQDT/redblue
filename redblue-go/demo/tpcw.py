"""
tpcw.py — Simplified TPC-W e-commerce scenario.

Operations:
  doCart(qty)        — local session update only; no replication [BLUE local]
  doBuyConfirm()     — reads cart, then:
    projected_stock >= threshold  -> doBuyConfirmDecre'(qty)    [RED]
    net_change > 0                -> doBuyConfirmIncre'(delta)  [BLUE]  (restock path)
    else                          -> doBuyConfirmFail'()         [BLUE]  (no-op)

State:
  stock — shared global inventory (replicated)
  cart  — local per-session quantity (NOT replicated)
"""
from __future__ import annotations

from typing import Optional

from models import Color, ShadowOp
from node import ReplicaNode


# ── Shadow apply functions ────────────────────────────────────────────────────

def _decre(state, payload): state["stock"] -= payload["qty"]
def _incre(state, payload): state["stock"] += payload["delta"]
def _noop(state, payload):  pass


# ── Scenario ──────────────────────────────────────────────────────────────────

class TpcwScenario:
    """Two-site TPC-W demo (eu / us)."""

    def __init__(self, eu: ReplicaNode, us: ReplicaNode,
                 threshold: int = 10, restock: int = 21) -> None:
        self.eu        = eu
        self.us        = us
        self.threshold = threshold
        self.restock   = restock

        for node in (eu, us):
            node.state = {"stock": 15, "cart": 0}
            node.register_op("doBuyConfirmDecre'", _decre)
            node.register_op("doBuyConfirmIncre'", _incre)
            node.register_op("doBuyConfirmFail'",  _noop)

    def _node(self, site: str) -> ReplicaNode:
        return self.eu if site == "eu" else self.us

    # ── Generators ───────────────────────────────────────────────────────────

    def do_cart(self, site: str, qty: int) -> None:
        """Local-only cart update — no shadow replication needed."""
        if qty <= 0:
            return
        node = self._node(site)
        node.state["cart"] += qty
        node.add_log(site, f"doCart(qty={qty})",
                     "local session update only; no shared-stock side effects",
                     f"doCart'(+{qty})", Color.BLUE)

    def do_buy_confirm(self, site: str) -> Optional[Color]:
        """Generator decides red vs blue based on current local stock."""
        node = self._node(site)
        qty  = node.state["cart"]

        if qty <= 0:
            node.add_log(site, "doBuyConfirm(qty=0)",
                         "empty cart — no shadow emitted",
                         "doBuyConfirmSkip'()", Color.BLUE)
            return None

        stock     = node.get_state()["stock"]
        projected = stock - qty

        if projected >= self.threshold:
            # Safe to decrement: stock stays above threshold. Serialize globally (RED).
            shadow = ShadowOp("doBuyConfirmDecre'", Color.RED, {"qty": qty}, _decre)
            node.add_log(site, f"doBuyConfirm(qty={qty})",
                         f"projected {stock}-{qty}={projected} >= {self.threshold} "
                         f"-> RED decrement (globally serialized)",
                         f"doBuyConfirmDecre'(qty={qty})", Color.RED)
            node.apply_red(shadow)    # sync barrier + atomic apply to both
            node.state["cart"] = 0
            return Color.RED

        # Stock would drop below threshold — trigger restock.
        net = self.restock - qty
        if net > 0:
            # Net effect is positive (+stock), safe to replicate async. BLUE.
            shadow = ShadowOp("doBuyConfirmIncre'", Color.BLUE, {"delta": net}, _incre)
            node.add_log(site, f"doBuyConfirm(qty={qty})",
                         f"projected {projected} < {self.threshold}; "
                         f"restock path: net={self.restock}-{qty}={net} > 0 -> BLUE incre",
                         f"doBuyConfirmIncre'(delta=+{net})", Color.BLUE)
            node.apply_blue(shadow)
            node.state["cart"] = 0
            return Color.BLUE

        # Net change <= 0: cannot guarantee invariant — emit no-op (BLUE).
        shadow = ShadowOp("doBuyConfirmFail'", Color.BLUE, {}, _noop)
        node.add_log(site, f"doBuyConfirm(qty={qty})",
                     f"net={net} <= 0; cannot guarantee invariant -> BLUE no-op",
                     "doBuyConfirmFail'()", Color.BLUE)
        node.apply_blue(shadow)
        return Color.BLUE

    # ── Demo script ───────────────────────────────────────────────────────────

    def run_demo(self) -> None:
        """
        eu adds 2 items, us adds 9 items.
        eu confirms first -> stock safe -> RED decrement.
        us confirms next  -> stock may be low -> restock BLUE path.
        """
        self.do_cart("eu", 2)
        self.do_cart("us", 9)
        self.do_buy_confirm("eu")
        self.do_buy_confirm("us")

        self.eu.flush_blues()
        self.us.flush_blues()
