"""GPU echo fixture for R7 (GPU-01..04). Python standard library only; not a model adapter.

It is the echo fixture plus real GPU work through the CUDA driver API (`libcuda.so.1`, which the
NVIDIA container runtime injects into GPU containers, so the image needs no CUDA toolkit):

- at start it opens the first device and reports it on `/gpu` (name, total and free memory);
- each websocket session allocates SESSION_GPU_MIB of device memory, writes it, and holds it
  until the session ends, then frees it, so GPU memory visibly rises during a session and must
  return to the idle baseline after the platform's recycle (GPU-03);
- echo replies are unchanged, so the harness's first-output and timing probes work as for echo.

`/health` fails when no GPU is usable, unless GPU_FIXTURE_OPTIONAL=1 (local rehearsals without a
GPU). CUDA_LIBRARY overrides the library path (tests use a fake).
"""

import base64
import ctypes
import hashlib
import json
import os
import struct
import threading
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

INSTANCE = uuid.uuid4().hex
LIMIT = 1024 * 1024
MIB = 1024 * 1024
WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"


class Gpu:
    """The first CUDA device through the driver API; every call holds one lock."""

    def __init__(self, library, session_mib):
        self.lock = threading.Lock()
        self.session_bytes = session_mib * MIB
        self.error, self.name, self.held, self.sessions = None, "", 0, 0
        self.cuda = self.ctx = None
        try:
            self.cuda = ctypes.CDLL(library)
            self.check(self.cuda.cuInit(0), "cuInit")
            device = ctypes.c_int()
            self.check(self.cuda.cuDeviceGet(ctypes.byref(device), 0), "cuDeviceGet")
            name = ctypes.create_string_buffer(256)
            self.check(self.cuda.cuDeviceGetName(name, 256, device), "cuDeviceGetName")
            self.name = name.value.decode(errors="replace")
            ctx = ctypes.c_void_p()
            self.check(self.cuda.cuCtxCreate_v2(ctypes.byref(ctx), 0, device), "cuCtxCreate")
            self.ctx = ctx
        except (OSError, RuntimeError) as exc:
            self.error = str(exc)

    @staticmethod
    def check(code, call):
        if code != 0:
            raise RuntimeError(f"{call} failed with CUDA error {code}")

    def bind(self):
        self.check(self.cuda.cuCtxSetCurrent(self.ctx), "cuCtxSetCurrent")

    def memory(self):
        """Free and total device memory in bytes."""
        free, total = ctypes.c_size_t(), ctypes.c_size_t()
        with self.lock:
            self.bind()
            self.check(
                self.cuda.cuMemGetInfo_v2(ctypes.byref(free), ctypes.byref(total)), "cuMemGetInfo"
            )
        return free.value, total.value

    def acquire(self):
        """Allocate and write one session's memory; returns the device pointer."""
        pointer = ctypes.c_uint64()
        with self.lock:
            self.bind()
            self.check(
                self.cuda.cuMemAlloc_v2(ctypes.byref(pointer), ctypes.c_size_t(self.session_bytes)),
                "cuMemAlloc",
            )
            try:
                self.check(
                    self.cuda.cuMemsetD8_v2(
                        pointer, ctypes.c_ubyte(0x5A), ctypes.c_size_t(self.session_bytes)
                    ),
                    "cuMemsetD8",
                )
                self.check(self.cuda.cuCtxSynchronize(), "cuCtxSynchronize")
            except RuntimeError:
                self.cuda.cuMemFree_v2(pointer)
                raise
            self.held += self.session_bytes
            self.sessions += 1
        return pointer

    def release(self, pointer):
        with self.lock:
            self.bind()
            self.check(self.cuda.cuMemFree_v2(pointer), "cuMemFree")
            self.held -= self.session_bytes

    def report(self):
        out = {
            "instance": INSTANCE,
            "ok": self.error is None,
            "name": self.name,
            "session_mib": self.session_bytes // MIB,
            "held_mib": self.held // MIB,
            "sessions": self.sessions,
        }
        if self.error:
            out["error"] = self.error
            return out
        try:
            free, total = self.memory()
            out.update({"free_mib": free // MIB, "total_mib": total // MIB})
        except RuntimeError as exc:
            out.update({"ok": False, "error": str(exc)})
        return out


GPU = None
OPTIONAL = os.environ.get("GPU_FIXTURE_OPTIONAL") == "1"


class Echo(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def reply(self, code, body, kind="text/plain"):
        self.send_response(code)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("X-Echo-Instance", INSTANCE)
        self.end_headers()
        self.wfile.write(body)
        self.wfile.flush()

    def do_GET(self):
        if self.path == "/gpu":
            report = GPU.report()
            return self.reply(
                200 if report["ok"] else 503, json.dumps(report).encode(), "application/json"
            )
        if self.path in ("/health", "/instance"):
            if GPU.error and not OPTIONAL:
                return self.reply(503, f"no usable GPU: {GPU.error}".encode())
            return self.reply(200, INSTANCE.encode())
        if self.path != "/echo" or self.headers.get("Upgrade", "").lower() != "websocket":
            return self.reply(404, b"not found")
        pointer = None
        if GPU.error is None:
            try:
                pointer = GPU.acquire()
            except RuntimeError as exc:
                return self.reply(503, f"session GPU memory: {exc}".encode())
        elif not OPTIONAL:
            return self.reply(503, f"no usable GPU: {GPU.error}".encode())
        try:
            self.upgrade()
            self.echo()
        finally:
            if pointer is not None:
                GPU.release(pointer)

    def upgrade(self):
        key = self.headers.get("Sec-WebSocket-Key", "")
        accept = base64.b64encode(hashlib.sha1((key + WS_GUID).encode()).digest()).decode()
        self.send_response(101)
        self.send_header("Upgrade", "websocket")
        self.send_header("Connection", "Upgrade")
        self.send_header("Sec-WebSocket-Accept", accept)
        self.end_headers()
        self.close_connection = True

    def echo(self):
        """Echo application bytes without assigning any semantics to their content."""
        fragments, kind = bytearray(), None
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
                data = bytes(b ^ mask[i % 4] for i, b in enumerate(self.read_exact(length)))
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


def main():
    global GPU
    GPU = Gpu(
        os.environ.get("CUDA_LIBRARY", "libcuda.so.1"),
        int(os.environ.get("SESSION_GPU_MIB", "1024")),
    )
    ThreadingHTTPServer(("0.0.0.0", int(os.environ.get("PORT", "8765"))), Echo).serve_forever()


if __name__ == "__main__":
    main()
