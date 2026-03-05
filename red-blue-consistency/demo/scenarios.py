from __future__ import annotations

from dataclasses import dataclass
import random
from typing import Dict, Optional

from .core import Color, ReplicaPair, ShadowOp


def add_amount(state: Dict[str, float], payload: Dict[str, float]) -> None:
    state["balance"] += payload["amount"]


def sub_amount(state: Dict[str, float], payload: Dict[str, float]) -> None:
    state["balance"] -= payload["amount"]


def no_op(_: Dict[str, float], __: Dict[str, float]) -> None:
    return


@dataclass
class BankDemo:
    """Paper-aligned bank demo (Figure 4/6 semantics)."""

    interest_rate: float = 0.05

    def __post_init__(self) -> None:
        self.engine = ReplicaPair(
            initial_states={
                "eu": {"balance": 100.0},
                "us": {"balance": 100.0},
            }
        )

    def deposit(self, site: str, amount: float) -> None:
        shadow = ShadowOp("deposit'", Color.BLUE, {"amount": amount}, add_amount)
        self.engine.add_log(
            site,
            f"deposit({amount})",
            "Generator is side-effect free; emits commutative +amount delta.",
            f"deposit'({amount})",
            Color.BLUE,
        )
        self.engine.apply_blue_shadow(site, shadow)

    def accrue_interest(self, site: str) -> None:
        # 按照论文：accrueinterest' 是 BLUE 操作！
        # Generator 计算 delta（基于本地状态），shadow 只是加法（可交换）
        local_balance = self.engine.state[site]["balance"]
        delta = round(local_balance * self.interest_rate, 2)
        shadow = ShadowOp("accrueinterest'", Color.BLUE, {"amount": delta}, add_amount)
        self.engine.add_log(
            site,
            "accrueinterest()",
            f"Generator computes delta=balance*rate={local_balance}*{self.interest_rate}={delta}. "
            f"Shadow is +delta (blue, commutative).",
            f"accrueinterest'({delta})",
            Color.BLUE,
        )
        self.engine.apply_blue_shadow(site, shadow)

    def withdraw(self, site: str, amount: float) -> Color:
        self.engine.flush_pending_blue_syncs()
        local_balance = self.engine.state[site]["balance"]

        if local_balance >= amount:
            shadow = ShadowOp("withdrawAck'", Color.RED, {"amount": amount}, sub_amount)
            self.engine.add_log(
                site,
                f"withdraw({amount})",
                f"Generator check passed: {local_balance} >= {amount}.",
                f"withdrawAck'({amount})",
                Color.RED,
            )
            self.engine.apply_red_shadow(shadow)
            return Color.RED

        shadow = ShadowOp("withdrawFail'", Color.BLUE, {}, no_op)
        self.engine.add_log(
            site,
            f"withdraw({amount})",
            f"Generator check failed: {local_balance} < {amount}.",
            "withdrawFail'()",
            Color.BLUE,
        )
        self.engine.apply_blue_shadow(site, shadow)
        return Color.BLUE

    def run_demo_script(self) -> None:
        self.deposit("eu", 20)
        self.accrue_interest("us")
        self.withdraw("us", 60)
        self.withdraw("eu", 70)
        self.engine.flush_pending_blue_syncs()

    def run_ratio_workload(self, total_shadow_ops: int, red_ratio: float, seed: int = 7) -> None:
        rng = random.Random(seed)
        target_red = max(0, min(total_shadow_ops, int(round(total_shadow_ops * red_ratio))))
        target_blue = max(0, total_shadow_ops - target_red)
        sites = ["eu", "us"]

        red_done = 0
        blue_done = 0

        # Red shadows in bank are withdrawAck' only. Use amount=balance/2 to keep
        # generating successful withdraws without draining balance to a hard floor.
        attempts = 0
        max_attempts = max(100, total_shadow_ops * 50)
        while red_done < target_red:
            attempts += 1
            if attempts > max_attempts:
                raise RuntimeError(
                    f"Unable to reach target red count ({target_red}) in bank workload."
                )
            site = rng.choice(sites)
            bal = self.engine.state[site]["balance"]
            if bal <= 0.0:
                # Recharge when numerically exhausted.
                self.deposit(site, 10.0)
                blue_done += 1
                continue
            amount = bal / 2.0
            color = self.withdraw(site, amount)
            if color == Color.RED:
                red_done += 1
            else:
                blue_done += 1

        # Blue shadows: deposit'/accrueinterest'/withdrawFail' mix.
        blue_mix = ("deposit", "interest", "withdraw_fail")
        while blue_done < target_blue:
            site = rng.choice(sites)
            op = rng.choice(blue_mix)
            if op == "deposit":
                self.deposit(site, float(rng.randint(1, 25)))
                blue_done += 1
            elif op == "interest":
                self.accrue_interest(site)
                blue_done += 1
            else:
                self.engine.flush_pending_blue_syncs()
                bal = self.engine.state[site]["balance"]
                # Force generator to emit withdrawFail' (blue no-op)
                color = self.withdraw(site, bal + rng.uniform(1000.0, 2000.0))
                if color == Color.BLUE:
                    blue_done += 1
                else:
                    red_done += 1

        self.engine.flush_pending_blue_syncs()


@dataclass
class TpcwDemo:
    """Minimal doCart + doBuyConfirm demo aligned with demo_2.html path logic."""

    threshold: int = 10
    restock_amount: int = 21

    def __post_init__(self) -> None:
        self.engine = ReplicaPair(
            initial_states={
                "eu": {"stock": 15, "cart": 0},
                "us": {"stock": 15, "cart": 0},
            }
        )

    def _buy_confirm_incre_apply(self, state: Dict[str, int], payload: Dict[str, int]) -> None:
        state["stock"] += payload["delta"]

    def _buy_confirm_decre_apply(self, state: Dict[str, int], payload: Dict[str, int]) -> None:
        state["stock"] -= payload["qty"]

    def do_cart(self, site: str, qty: int) -> None:
        if qty <= 0:
            return
        self.engine.add_log(
            site,
            f"doCart(qty={qty})",
            "Local session/cart update only; no shared-stock side effects.",
            f"doCart'(+{qty})",
            Color.BLUE,
        )
        self.engine.state[site]["cart"] += qty

    def reset_cart(self, site: str) -> None:
        cleared = self.engine.state[site]["cart"]
        if cleared == 0:
            return
        self.engine.add_log(
            site,
            "resetCart()",
            "Generator emits local session no-op for global state.",
            f"resetCart'(-{cleared})",
            Color.BLUE,
        )
        self.engine.state[site]["cart"] = 0

    def do_buy_confirm(self, site: str) -> Optional[Color]:
        qty = self.engine.state[site]["cart"]
        if qty <= 0:
            self.engine.add_log(
                site,
                "doBuyConfirm(qty=0)",
                "Empty cart: no shadow operation emitted.",
                "doBuyConfirmSkip'()",
                Color.BLUE,
            )
            return None

        self.engine.flush_pending_blue_syncs()
        stock = self.engine.state[site]["stock"]
        projected_stock = stock - qty

        if projected_stock >= self.threshold:
            # 路径 1：纯扣减，Red 操作（因为可能破坏库存 >= 0 的不变量）
            # 按照论文：Red 操作在全局序列化后必然提交，不做中途 abort
            shadow = ShadowOp(
                "doBuyConfirmDecre'",
                Color.RED,
                {"qty": qty},
                self._buy_confirm_decre_apply,
            )
            self.engine.add_log(
                site,
                f"doBuyConfirm(qty={qty})",
                (
                    f"Projected stock {projected_stock} >= {self.threshold}; "
                    "emit decrement shadow (red). Red operation will be globally serialized and committed."
                ),
                f"doBuyConfirmDecre'(qty={qty})",
                Color.RED,
            )
            self.engine.apply_red_shadow(shadow)
            self.engine.state[site]["cart"] = 0
            self.engine.add_log(
                "system",
                "globalCommit()",
                f"Red serialization committed decrement by {qty}.",
                "commit'()",
                Color.RED,
            )
            return Color.RED

        # 路径 2：触发补货
        net_change = self.restock_amount - qty
        if net_change > 0:
            # 净变动为正，整体增加库存，安全！Blue 操作
            shadow = ShadowOp(
                "doBuyConfirmIncre'",
                Color.BLUE,
                {"delta": net_change},
                self._buy_confirm_incre_apply,
            )
            self.engine.add_log(
                site,
                f"doBuyConfirm(qty={qty})",
                (
                    f"Projected stock {projected_stock} < {self.threshold}; "
                    f"restock path: net_change={net_change}>0 (safe, blue). "
                    f"Shadow = +{net_change} (restock_amount - qty)."
                ),
                f"doBuyConfirmIncre'(delta=+{net_change})",
                Color.BLUE,
            )
            self.engine.apply_blue_shadow(site, shadow)
            self.engine.state[site]["cart"] = 0
            return Color.BLUE

        # 路径 3：净变动 <= 0，不能保证安全，生成 fail no-op
        shadow = ShadowOp("doBuyConfirmFail'", Color.BLUE, {}, no_op)
        self.engine.add_log(
            site,
            f"doBuyConfirm(qty={qty})",
            f"Restock path: net_change={net_change}<=0; "
            f"cannot guarantee invariant, emit fail/no-op shadow.",
            "doBuyConfirmFail'()",
            Color.BLUE,
        )
        self.engine.apply_blue_shadow(site, shadow)
        return Color.BLUE

    def run_demo_script(self) -> None:
        self.do_cart("eu", 2)
        self.do_cart("us", 9)
        self.do_buy_confirm("eu")
        self.do_buy_confirm("us")
        self.engine.flush_pending_blue_syncs()

    def run_ratio_workload(self, total_shadow_ops: int, red_ratio: float, seed: int = 11) -> None:
        rng = random.Random(seed)
        target_red = max(0, min(total_shadow_ops, int(round(total_shadow_ops * red_ratio))))
        target_blue = max(0, total_shadow_ops - target_red)
        sites = ["eu", "us"]
        red_done = 0
        blue_done = 0

        while red_done < target_red:
            site = sites[red_done % 2]
            self.reset_cart(site)
            local_stock = self.engine.state[site]["stock"]
            if local_stock < self.threshold + 1:
                if blue_done >= target_blue:
                    break
                # Top-up via incre path (blue): qty s.t. projected<threshold and delta>0.
                qty_incre = max(1, local_stock - self.threshold + 1)
                self.do_cart(site, qty_incre)
                color = self.do_buy_confirm(site)
                if color == Color.BLUE:
                    blue_done += 1
                continue

            self.do_cart(site, 1)
            color = self.do_buy_confirm(site)
            if color == Color.RED:
                red_done += 1
            elif color == Color.BLUE:
                blue_done += 1

        if red_done < target_red:
            raise RuntimeError(
                f"Unable to reach target red count ({target_red}); increase total ops or lower red ratio."
            )

        while blue_done < target_blue:
            site = rng.choice(sites)
            self.reset_cart(site)
            stock = self.engine.state[site]["stock"]
            # Force fail path (blue no-op): qty >= stock + restock_amount.
            qty = max(self.restock_amount, stock + self.restock_amount)
            self.do_cart(site, qty)
            color = self.do_buy_confirm(site)
            if color == Color.BLUE:
                blue_done += 1
            elif color == Color.RED:
                red_done += 1

        self.engine.flush_pending_blue_syncs()
