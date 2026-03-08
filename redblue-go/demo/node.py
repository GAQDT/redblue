"""
node.py — Cross-platform replica node.

Each ReplicaNode runs a ThreadingTCPServer (works on Win / Mac / Linux).
Protocol: newline-delimited JSON over TCP.

Message types (client → server):
  apply_blue   — apply a shadow op (blue replication)
  flush_barrier — drain own blue queue, then ack
  apply_red    — apply a shadow op atomically (red replication)
  get_state    — return current state dict

Blue op flow:
  apply locally → enqueue async send to each peer

Red op flow:
  1. drain own blue queue (all pending outgoing blue sends finish)
  2. send flush_barrier to every peer (they drain too)
  3. apply shadow to self
  4. send apply_red to every peer (synchronous, in order)
"""
from __future__ import annotations

import json
import socket
import socketserver
import threading
from queue import Empty, Queue
from typing import Any, Callable, Dict, List, Optional, Tuple

from models import Color, LogEntry, ShadowOp


class _Server(socketserver.ThreadingTCPServer):
    """ThreadingTCPServer with sensible defaults for all platforms."""
    allow_reuse_address = True
    daemon_threads = True          # handler threads won't block process exit
    block_on_close = False         # shutdown() returns quickly


class ReplicaNode:
    def __init__(self, node_id: str, host: str, port: int) -> None:
        self.node_id = node_id
        self.host    = host
        self.port    = port

        self.state:   Dict[str, Any]             = {}
        self.peers:   List[Tuple[str, int]]      = []   # (host, port)

        self._handlers: Dict[str, Callable]      = {}
        self._state_lock                         = threading.Lock()
        self._blue_q:   Queue                    = Queue()
        self._server:   Optional[_Server]        = None
        self.logs:      List[LogEntry]           = []
        self._log_lock                           = threading.Lock()

    # ── Registration ─────────────────────────────────────────────────────────

    def register_op(self, name: str, fn: Callable) -> None:
        """Register a named apply function so remote nodes can call it by name."""
        self._handlers[name] = fn

    # ── Lifecycle ─────────────────────────────────────────────────────────────

    def start(self) -> None:
        """Start TCP server and background blue-queue worker threads."""
        node = self

        class _Handler(socketserver.StreamRequestHandler):
            def handle(self):
                try:
                    raw = self.rfile.readline()
                    if not raw:
                        return
                    msg  = json.loads(raw.decode())
                    resp = node._dispatch(msg)
                except Exception as exc:
                    resp = {"status": "error", "msg": str(exc)}
                self.wfile.write((json.dumps(resp) + "\n").encode())

        self._server = _Server((self.host, self.port), _Handler)
        threading.Thread(target=self._server.serve_forever, daemon=True,
                         name=f"srv-{self.node_id}").start()
        threading.Thread(target=self._blue_worker, daemon=True,
                         name=f"blue-{self.node_id}").start()

    def stop(self) -> None:
        if self._server:
            self._server.shutdown()

    # ── Server-side message dispatch ──────────────────────────────────────────

    def _dispatch(self, msg: dict) -> dict:
        t = msg.get("type")

        if t == "apply_blue":
            fn = self._handlers.get(msg["op"])
            if fn is None:
                return {"status": "error", "msg": f"unknown op: {msg['op']}"}
            with self._state_lock:
                fn(self.state, msg["payload"])
            return {"status": "ok"}

        if t == "flush_barrier":
            # Block until our own outgoing blue queue is fully drained.
            self._blue_q.join()
            return {"status": "ok"}

        if t == "apply_red":
            fn = self._handlers.get(msg["op"])
            if fn is None:
                return {"status": "error", "msg": f"unknown op: {msg['op']}"}
            with self._state_lock:
                fn(self.state, msg["payload"])
            return {"status": "ok"}

        if t == "get_state":
            with self._state_lock:
                return {"status": "ok", "state": dict(self.state)}

        return {"status": "error", "msg": f"unknown type: {t}"}

    # ── Blue queue ────────────────────────────────────────────────────────────

    def _blue_worker(self) -> None:
        while True:
            try:
                task = self._blue_q.get(timeout=0.05)
                try:
                    task()
                finally:
                    self._blue_q.task_done()
            except Empty:
                continue

    # ── RPC helper ────────────────────────────────────────────────────────────

    def _rpc(self, host: str, port: int, msg: dict) -> dict:
        with socket.create_connection((host, port), timeout=5.0) as s:
            s.sendall((json.dumps(msg) + "\n").encode())
            buf = b""
            while not buf.endswith(b"\n"):
                chunk = s.recv(4096)
                if not chunk:
                    break
                buf += chunk
        return json.loads(buf.decode())

    # ── Public consistency API ────────────────────────────────────────────────

    def add_log(self, site: str, original_op: str,
                generator_msg: str, shadow_name: str, color: Color) -> None:
        with self._log_lock:
            self.logs.append(LogEntry(site, original_op, generator_msg,
                                      shadow_name, color))

    def apply_blue(self, shadow: ShadowOp) -> None:
        """
        Apply shadow locally (immediate), then enqueue async send to each peer.
        Returns as soon as local apply is done; replication happens in background.
        """
        with self._state_lock:
            shadow.apply(self.state)

        for host, port in self.peers:
            msg = {"type": "apply_blue", "op": shadow.name, "payload": shadow.payload}
            self._blue_q.put(lambda h=host, p=port, m=msg: self._rpc(h, p, m))

    def apply_red(self, shadow: ShadowOp) -> None:
        """
        Globally serialized red operation:
          1. Drain own blue queue (pending outgoing sends complete).
          2. Tell each peer to drain its own blue queue (flush_barrier).
          3. Apply shadow to self.
          4. Apply shadow to each peer (synchronous RPC, in order).
        """
        # Step 1 — our outgoing blue queue must be empty
        self._blue_q.join()

        # Step 2 — peer's outgoing blue queues must also be empty
        for host, port in self.peers:
            self._rpc(host, port, {"type": "flush_barrier"})

        # Step 3 — apply locally
        with self._state_lock:
            shadow.apply(self.state)

        # Step 4 — apply to each peer
        for host, port in self.peers:
            self._rpc(host, port, {
                "type":    "apply_red",
                "op":      shadow.name,
                "payload": shadow.payload,
            })

    def get_state(self) -> Dict[str, Any]:
        with self._state_lock:
            return dict(self.state)

    def flush_blues(self) -> None:
        """Wait until all pending blue outgoing sends have finished."""
        self._blue_q.join()
