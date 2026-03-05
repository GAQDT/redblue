from __future__ import annotations

from collections import deque
from dataclasses import dataclass
from enum import Enum
from typing import Any, Callable, Deque, Dict, List


class Color(str, Enum):
    BLUE = "blue"
    RED = "red"


@dataclass
class ShadowOp:
    name: str
    color: Color
    payload: Dict[str, Any]
    apply_fn: Callable[[Dict[str, Any], Dict[str, Any]], None]

    def apply(self, state: Dict[str, Any]) -> None:
        self.apply_fn(state, self.payload)


@dataclass
class LogEntry:
    site: str
    original_op: str
    generator_msg: str
    shadow_op: str
    color: Color


class ReplicaPair:
    """Two-site demo engine for RedBlue with async blue + serialized red."""

    def __init__(self, initial_states: Dict[str, Dict[str, Any]]) -> None:
        self.state: Dict[str, Dict[str, Any]] = {
            "eu": dict(initial_states["eu"]),
            "us": dict(initial_states["us"]),
        }
        self.pending_blue_syncs: Deque[Callable[[], None]] = deque()
        self.logs: List[LogEntry] = []
        self.red_lock = False

    def add_log(
        self,
        site: str,
        original_op: str,
        generator_msg: str,
        shadow_op: str,
        color: Color,
    ) -> None:
        self.logs.append(
            LogEntry(
                site=site,
                original_op=original_op,
                generator_msg=generator_msg,
                shadow_op=shadow_op,
                color=color,
            )
        )

    @staticmethod
    def other(site: str) -> str:
        return "us" if site == "eu" else "eu"

    def enqueue_blue_sync(self, sync_fn: Callable[[], None]) -> None:
        self.pending_blue_syncs.append(sync_fn)

    def flush_pending_blue_syncs(self) -> None:
        if not self.pending_blue_syncs:
            return
        self.add_log(
            site="system",
            original_op="sync_barrier()",
            generator_msg="Red op requested: flush all in-flight blue shadow operations first.",
            shadow_op="FLUSH_BLUES()",
            color=Color.BLUE,
        )
        while self.pending_blue_syncs:
            fn = self.pending_blue_syncs.popleft()
            fn()

    def apply_blue_shadow(self, site: str, shadow: ShadowOp) -> None:
        shadow.apply(self.state[site])
        other = self.other(site)
        self.enqueue_blue_sync(lambda: shadow.apply(self.state[other]))

    def apply_red_shadow(self, shadow: ShadowOp) -> None:
        self.red_lock = True
        shadow.apply(self.state["eu"])
        shadow.apply(self.state["us"])
        self.red_lock = False

    def dump_state(self) -> str:
        return f"EU={self.state['eu']} | US={self.state['us']}"

    def print_logs(self) -> None:
        for idx, log in enumerate(self.logs, 1):
            print(
                f"[{idx:02d}] site={log.site} op={log.original_op} "
                f"| generator={log.generator_msg} "
                f"| shadow={log.shadow_op} ({log.color.value})"
            )

    def color_stats(self) -> Dict[str, int]:
        blue = 0
        red = 0
        for log in self.logs:
            if log.color == Color.BLUE:
                blue += 1
            elif log.color == Color.RED:
                red += 1
        return {"blue": blue, "red": red, "total": blue + red}
