"""Standard-library CPU echo client for the container-entry proof; no model semantics."""

import base64
import json
import os
import socket
import struct
import time
import urllib.request


def http(path, control=False):
    """Read the app or authenticated management endpoint."""
    headers = {"Authorization": "Bearer " + os.environ["SEMA_APP_CONTROL_TOKEN"]} if control else {}
    port = 8097 if control else 8765
    with urllib.request.urlopen(
        urllib.request.Request(f"http://127.0.0.1:{port}{path}", headers=headers), timeout=2
    ) as response:
        return response.read()


def wait_ready(sessions):
    """Wait for confirmed session accounting and recycle readiness."""
    deadline = time.monotonic() + 35
    while time.monotonic() < deadline:
        try:
            usage = json.loads(http("/usage", True))
            if usage["admission"]["failed_replicas"]:
                raise RuntimeError("replica_quarantined")
            count = sum(row["sessions"] for row in usage["usage"])
            if (
                count == sessions
                and usage["admission"]["held_sessions"] == 0
                and usage["admission"]["draining_replicas"] == 0
                and json.loads(http("/status", True))["ready"]
            ):
                return usage
        except (OSError, ValueError):
            pass
        time.sleep(0.05)
    raise RuntimeError("entry_not_ready_or_release_incomplete")


def exact(stream, size):
    """Read exactly the bounded frame payload."""
    data = b""
    while len(data) < size:
        chunk = stream.read(size - len(data))
        if not chunk:
            raise RuntimeError("unexpected_websocket_eof")
        data += chunk
    return data


def send(sock, opcode, payload):
    """Send one masked short client frame."""
    if len(payload) >= 126:
        raise ValueError("CPU fixture uses bounded short frames")
    mask = os.urandom(4)
    sock.sendall(
        bytes([128 | opcode, 128 | len(payload)])
        + mask
        + bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
    )


def read_message(sock, stream):
    """Reassemble bounded application messages, including streamed fragments."""
    kind = None
    payload = bytearray()
    while True:
        first, second = exact(stream, 2)
        final, opcode = bool(first & 128), first & 15
        length = second & 127
        if length == 126:
            length = struct.unpack("!H", exact(stream, 2))[0]
        elif length == 127:
            length = struct.unpack("!Q", exact(stream, 8))[0]
        if second & 128 or first & 112 or length > 4096:
            raise RuntimeError("invalid_or_oversized_server_frame")
        data = exact(stream, length)
        if opcode >= 8:
            if not final or length > 125:
                raise RuntimeError("invalid_control_frame")
            if opcode == 9:
                send(sock, 10, data)
                continue
            if opcode == 10:
                continue
            raise RuntimeError("websocket_closed_before_message")
        if opcode in (1, 2) and kind is None:
            kind = opcode
        elif opcode != 0 or kind is None:
            raise RuntimeError("invalid_message_fragment")
        payload.extend(data)
        if len(payload) > 4096:
            raise RuntimeError("oversized_server_message")
        if final:
            return kind, bytes(payload)


def echo():
    """Exchange opaque text and binary messages through the gateway."""
    with socket.create_connection(("127.0.0.1", 8080), timeout=5) as sock:
        key = base64.b64encode(os.urandom(16)).decode()
        request = (
            "GET /v1/apps/echo/sessions HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n"
            "Upgrade: websocket\r\nConnection: Upgrade\r\n"
            "Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: "
            + key
            + "\r\nAuthorization: Bearer "
            + os.environ["SEMA_APP_SESSION_TOKEN"]
            + "\r\n\r\n"
        )
        sock.sendall(request.encode())
        stream = sock.makefile("rb")
        if b" 101 " not in stream.readline(4096):
            raise RuntimeError("websocket_upgrade_failed")
        for _ in range(100):
            line = stream.readline(4096)
            if line == b"\r\n":
                break
            if not line:
                raise RuntimeError("incomplete_upgrade_headers")
        else:
            raise RuntimeError("oversized_upgrade_headers")
        for opcode, payload in (
            (1, b"opaque text; no JSON envelope"),
            (2, bytes([0, 1, 255, 128, 0])),
        ):
            send(sock, opcode, payload)
            actual_opcode, actual_payload = read_message(sock, stream)
            if actual_opcode != opcode or actual_payload != payload:
                raise RuntimeError("application_payload_changed")
        send(sock, 8, struct.pack("!H", 1000))
        stream.close()


def main():
    """Prove two sessions and fresh instances after automatic recycling."""
    wait_ready(0)
    first = http("/instance").decode()
    echo()
    wait_ready(1)
    second = http("/instance").decode()
    if first == second:
        raise RuntimeError("first_session_not_recycled")
    echo()
    usage = wait_ready(2)
    if second == http("/instance").decode():
        raise RuntimeError("second_session_not_recycled")
    print(
        json.dumps(
            {
                "status": "pass",
                "sessions": 2,
                "fresh_after_each_close": True,
                "opaque_text_binary": True,
                "usage": usage["usage"],
            }
        )
    )


if __name__ == "__main__":
    main()
