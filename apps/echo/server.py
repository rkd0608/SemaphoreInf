"""Weights-free echo fixture. Uses only Python's standard library; not a model adapter."""
import base64
import hashlib
import os
import struct
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

INSTANCE = uuid.uuid4().hex
LIMIT = 1024 * 1024


class Echo(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def reply(self, code, body):
        self.send_response(code)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("X-Echo-Instance", INSTANCE)
        self.end_headers()
        self.wfile.write(body)
        self.wfile.flush()

    def do_GET(self):
        if self.path in ("/health", "/instance"):
            return self.reply(200, INSTANCE.encode())
        if self.path != "/echo" or self.headers.get("Upgrade", "").lower() != "websocket":
            return self.reply(404, b"not found")
        key = self.headers.get("Sec-WebSocket-Key", "")
        accept = base64.b64encode(hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
        self.send_response(101)
        self.send_header("Upgrade", "websocket")
        self.send_header("Connection", "Upgrade")
        self.send_header("Sec-WebSocket-Accept", accept)
        self.end_headers()
        self.close_connection = True
        # Echo application bytes without assigning any semantics to their content.
        fragments = bytearray()
        kind = None
        try:
            while True:
                first, second = self.read_exact(2)
                final, opcode = bool(first & 128), first & 15
                length = second & 127
                if not second & 128 or first & 112:
                    break
                if length == 126:
                    length = struct.unpack("!H", self.read_exact(2))[0]
                elif length == 127:
                    length = struct.unpack("!Q", self.read_exact(8))[0]
                if length > LIMIT or (opcode >= 8 and (not final or length > 125)):
                    break
                mask = self.read_exact(4)
                data = self.read_exact(length)
                data = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
                if opcode == 8:
                    self.frame(8, data)
                    break
                if opcode == 9:
                    self.frame(10, data)
                    continue
                if opcode == 10:
                    continue
                if opcode in (1, 2) and kind is None:
                    kind = opcode
                elif opcode != 0 or kind is None:
                    break
                fragments.extend(data)
                if len(fragments) > LIMIT:
                    break
                if final:
                    self.frame(kind, bytes(fragments))
                    fragments.clear()
                    kind = None
        except (EOFError, OSError):
            pass

    def read_exact(self, size):
        data = self.rfile.read(size)
        if len(data) != size:
            raise EOFError()
        return data

    def frame(self, opcode, data):
        length = len(data)
        header = bytes([128 | opcode])
        if length < 126:
            header += bytes([length])
        elif length <= 65535:
            header += bytes([126]) + struct.pack("!H", length)
        else:
            header += bytes([127]) + struct.pack("!Q", length)
        self.wfile.write(header + data)
        self.wfile.flush()

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        if self.path != "/echo" or length < 0 or length > LIMIT:
            return self.reply(400, b"invalid echo request")
        self.reply(200, self.rfile.read(length))


def serve():
    """Serve HTTP and WebSocket echo; TLS (wss) when TLS_CERT and TLS_KEY name PEM files.

    TLS lets a benchmark's direct arm pay the same client TLS cost as the proxied arm, whose
    TLS ends at the public edge (plan 23 fairness); the load client refuses non-loopback ws.
    """
    server = ThreadingHTTPServer(("0.0.0.0", int(os.environ.get("PORT", "8765"))), Echo)
    cert, key = os.environ.get("TLS_CERT"), os.environ.get("TLS_KEY")
    if cert and key:
        import ssl

        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(cert, key)
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == "__main__":
    serve()
