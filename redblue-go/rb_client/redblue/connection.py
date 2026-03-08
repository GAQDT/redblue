"""connection.py — Low-level JSON/TCP connection to a RedBlue node."""
from __future__ import annotations

import json
import socket


class Connection:
    """One persistent TCP connection to a single RedBlue node."""

    def __init__(self, host: str = "127.0.0.1", port: int = 8001, timeout: float = 5.0):
        self.host = host
        self.port = port
        self.timeout = timeout
        self._sock: socket.socket | None = None

    def connect(self) -> None:
        s = socket.create_connection((self.host, self.port), timeout=self.timeout)
        self._sock = s

    def close(self) -> None:
        if self._sock:
            self._sock.close()
            self._sock = None

    def send(self, msg: dict) -> dict:
        """Send one JSON message and return the parsed reply."""
        if self._sock is None:
            self.connect()
        data = (json.dumps(msg) + "\n").encode()
        self._sock.sendall(data)
        return self._recv()

    def _recv(self) -> dict:
        buf = b""
        while b"\n" not in buf:
            chunk = self._sock.recv(4096)
            if not chunk:
                raise ConnectionError("connection closed by server")
            buf += chunk
        line, _ = buf.split(b"\n", 1)
        return json.loads(line)

    def __enter__(self):
        self.connect()
        return self

    def __exit__(self, *_):
        self.close()
