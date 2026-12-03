"""Weights-free HTTP-streaming fixture. Only Python's standard library; not a model adapter."""

import json
import os
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

INSTANCE = uuid.uuid4().hex
LIMIT = 1024 * 1024


class Stream(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def reply(self, code, body):
        self.send_response(code)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("X-Stream-Instance", INSTANCE)
        self.end_headers()
        self.wfile.write(body)
        self.wfile.flush()

    def do_GET(self):
        if self.path in ("/health", "/instance"):
            return self.reply(200, INSTANCE.encode())
        return self.reply(404, b"not found")

    def chunk(self, data):
        self.wfile.write(f"{len(data):x}\r\n".encode() + data + b"\r\n")
        self.wfile.flush()

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        if self.path != "/v1/generate" or length < 0 or length > LIMIT:
            return self.reply(404, b"not found")
        self.rfile.read(length)
        # Stream answer chunks as they are produced, without any platform-facing semantics.
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()
        for i in range(12):
            self.chunk(json.dumps({"token": f"{INSTANCE[:8]}-{i}", "seq": i}).encode())
            time.sleep(0.05)
        self.wfile.write(b"0\r\n\r\n")
        self.wfile.flush()


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", int(os.environ.get("PORT", "8765"))), Stream).serve_forever()
