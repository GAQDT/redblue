"""client.py — High-level RedBlue node client."""
from __future__ import annotations

from .connection import Connection


class RedBlueClient:
    """
    High-level client for a single RedBlue node (redblue-go JSON/TCP protocol).

    Protocol messages
    -----------------
    apply_blue  {"type":"apply_blue",  "op":"<name>", "payload":{...}}
    apply_red   {"type":"apply_red",   "op":"<name>", "payload":{...}}
    flush       {"type":"flush_barrier"}
    get_state   {"type":"get_state"}
    """

    def __init__(self, host: str = "127.0.0.1", port: int = 8001):
        self._conn = Connection(host, port)

    def connect(self) -> "RedBlueClient":
        self._conn.connect()
        return self

    def close(self) -> None:
        self._conn.close()

    # ── Core operations ───────────────────────────────────────────────────────

    def apply_blue(self, op: str, payload: dict | None = None) -> dict:
        """Replicate a blue (commutative) shadow op to this node."""
        return self._conn.send({"type": "apply_blue", "op": op, "payload": payload or {}})

    def apply_red(self, op: str, payload: dict | None = None) -> dict:
        """Apply a red (globally serialized) shadow op to this node."""
        return self._conn.send({"type": "apply_red", "op": op, "payload": payload or {}})

    def flush(self) -> dict:
        """Ask this node to drain its outgoing blue queue and acknowledge."""
        return self._conn.send({"type": "flush_barrier"})

    def get_state(self) -> dict:
        """Return the current state snapshot of this node."""
        resp = self._conn.send({"type": "get_state"})
        return resp.get("state", {})

    # ── Context manager ───────────────────────────────────────────────────────

    def __enter__(self):
        return self.connect()

    def __exit__(self, *_):
        self.close()
