"""
models.py — Core data types for RedBlue consistency.
"""
from __future__ import annotations

from dataclasses import dataclass
from enum import Enum
from typing import Any, Callable, Dict


class Color(str, Enum):
    BLUE = "blue"   # commutative, eventually consistent
    RED  = "red"    # must be globally serialized


@dataclass
class ShadowOp:
    """The replicable unit: name + color + payload + how to apply it."""
    name:     str
    color:    Color
    payload:  Dict[str, Any]
    apply_fn: Callable[[Dict[str, Any], Dict[str, Any]], None]

    def apply(self, state: Dict[str, Any]) -> None:
        self.apply_fn(state, self.payload)


@dataclass
class LogEntry:
    site:         str
    original_op:  str
    generator_msg: str
    shadow_name:  str
    color:        Color
