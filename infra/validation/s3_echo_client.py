"""Customer echo example: exact text/binary exchange through an admitted WebSocket."""

import base64
import hashlib
import json
import os
import socket
import ssl
import struct
from urllib.parse import urlsplit

from infra.validation.app_entry_probe import read_message, send


def main():
    """Use the operator-supplied gateway URL and tenant key without printing the key."""
    url = urlsplit(os.environ["SEMA_GATEWAY_URL"])
    token = os.environ["SEMA_API_KEY"]
    if url.scheme not in ("ws", "wss") or not url.hostname:
        raise ValueError("SEMA_GATEWAY_URL_must_be_ws_or_wss")
    if any(c in token for c in "\r\n"):
        raise ValueError("invalid_tenant_key")
    port = url.port or (443 if url.scheme == "wss" else 80)
    sock = socket.create_connection((url.hostname, port), timeout=10)
    if url.scheme == "wss":
        sock = ssl.create_default_context().wrap_socket(sock, server_hostname=url.hostname)
    with sock:
        key = base64.b64encode(os.urandom(16)).decode()
        host = url.netloc
        request = (
            "GET /v1/apps/echo/sessions HTTP/1.1\r\nHost: " + host + "\r\n"
            "Upgrade: websocket\r\nConnection: Upgrade\r\n"
            "Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + "\r\n"
            "Authorization: Bearer " + token + "\r\n\r\n"
        )
        sock.sendall(request.encode())
        with sock.makefile("rb") as stream:
            if b" 101 " not in stream.readline(4096):
                raise RuntimeError("gateway_refused_session_check_app_status")
            headers = {}
            for _ in range(100):
                line = stream.readline(4096)
                if line == b"\r\n":
                    break
                if not line:
                    raise RuntimeError("incomplete_upgrade")
                name, value = line.decode().split(":", 1)
                headers[name.lower()] = value.strip()
            else:
                raise RuntimeError("oversized_upgrade")
            expected = base64.b64encode(
                hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()
            ).decode()
            if headers.get("sec-websocket-accept") != expected:
                raise RuntimeError("invalid_websocket_upgrade")
            for opcode, payload in ((1, b"hello Semaphore"), (2, bytes([0, 1, 255, 128]))):
                send(sock, opcode, payload)
                if read_message(sock, stream) != (opcode, payload):
                    raise RuntimeError("echo_payload_changed")
            send(sock, 8, struct.pack("!H", 1000))
            print(
                json.dumps(
                    {
                        "status": "pass",
                        "text_binary_echo": True,
                        "session_id": headers.get("x-semaphore-session-id"),
                    }
                )
            )


if __name__ == "__main__":
    main()
