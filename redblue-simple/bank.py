"""
bank.py — Bank scenario (aligned with OSDI'12 RedBlue paper, Figure 4/6).

Operations:
  deposit(amount)       -> deposit'(amount)          [BLUE]  commutative add
  accrue_interest()     -> accrueinterest'(delta)    [BLUE]  computed delta, commutative add
  withdraw(amount)      -> withdrawAck'(amount)       [RED]   balance >= amount (serialize)
                        -> withdrawFail'()            [BLUE]  balance < amount (no-op)
"""
from __future__ import annotations

from models import Color, ShadowOp
from node import ReplicaNode


# ── Shadow apply functions ────────────────────────────────────────────────────

def _add(state, payload):  state["balance"] += payload["amount"]
def _sub(state, payload):  state["balance"] -= payload["amount"]
def _noop(state, payload): pass


# ── Scenario ──────────────────────────────────────────────────────────────────

class BankScenario:
    """Two-site bank demo (eu / us)."""

    def __init__(self, eu: ReplicaNode, us: ReplicaNode,
                 interest_rate: float = 0.05) -> None:
        self.eu   = eu
        self.us   = us
        self.rate = interest_rate

        for node in (eu, us):
            node.state = {"balance": 100.0}
            node.register_op("deposit'",        _add)
            node.register_op("accrueinterest'", _add)
            node.register_op("withdrawAck'",    _sub)
            node.register_op("withdrawFail'",   _noop)

    def _node(self, site: str) -> ReplicaNode:
        return self.eu if site == "eu" else self.us

    # ── Generators ───────────────────────────────────────────────────────────

    def deposit(self, site: str, amount: float) -> None:
        node   = self._node(site)
        shadow = ShadowOp("deposit'", Color.BLUE, {"amount": amount}, _add)
        node.add_log(site, f"deposit({amount})",
                     f"side-effect free; emit commutative +{amount}",
                     f"deposit'({amount})", Color.BLUE)
        node.apply_blue(shadow)

    def accrue_interest(self, site: str) -> None:
        node  = self._node(site)
        bal   = node.get_state()["balance"]
        delta = round(bal * self.rate, 2)
        shadow = ShadowOp("accrueinterest'", Color.BLUE, {"amount": delta}, _add)
        node.add_log(site, "accrueinterest()",
                     f"compute delta = balance * rate = {bal} * {self.rate} = {delta}",
                     f"accrueinterest'({delta})", Color.BLUE)
        node.apply_blue(shadow)

    def withdraw(self, site: str, amount: float) -> Color:
        node = self._node(site)
        bal  = node.get_state()["balance"]

        if bal >= amount:
            shadow = ShadowOp("withdrawAck'", Color.RED, {"amount": amount}, _sub)
            node.add_log(site, f"withdraw({amount})",
                         f"balance {bal} >= {amount} -> RED path (serialize globally)",
                         f"withdrawAck'({amount})", Color.RED)
            node.apply_red(shadow)   # blocks until all replicas agree
            return Color.RED

        shadow = ShadowOp("withdrawFail'", Color.BLUE, {}, _noop)
        node.add_log(site, f"withdraw({amount})",
                     f"balance {bal} < {amount} -> BLUE no-op",
                     "withdrawFail'()", Color.BLUE)
        node.apply_blue(shadow)
        return Color.BLUE

    # ── Demo script ───────────────────────────────────────────────────────────

    def run_demo(self) -> None:
        """
        Reproduces the paper's Figure 6 trace:
          eu: deposit(20)
          us: accrue_interest()       (based on us local balance = 100)
          us: withdraw(60)            -> RED  (balance 105 >= 60)
          eu: withdraw(70)            -> RED  (after sync, balance 45 < 70 -> BLUE fail)
        """
        self.deposit("eu", 20)
        self.accrue_interest("us")
        self.withdraw("us", 60)
        self.withdraw("eu", 70)

        # Drain any remaining async blue ops
        self.eu.flush_blues()
        self.us.flush_blues()
