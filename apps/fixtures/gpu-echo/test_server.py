"""The GPU echo fixture against a fake CUDA driver library (no GPU needed)."""

import base64
import json
import os
import shutil
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent

FAKE_CUDA = r"""
#include <stddef.h>
#include <stdint.h>
#include <string.h>
static size_t total = 24ull << 30, used = 0;
static int ready = 0;
int cuInit(unsigned f) { ready = 1; return 0; }
int cuDeviceGet(int *d, int o) { *d = 0; return ready ? 0 : 3; }
int cuDeviceGetName(char *n, int l, int d) { strncpy(n, "Fake L40S", l); return 0; }
int cuCtxCreate_v2(void **c, unsigned f, int d) { *c = (void *)1; return 0; }
int cuCtxSetCurrent(void *c) { return 0; }
int cuCtxSynchronize(void) { return 0; }
int cuMemGetInfo_v2(size_t *f, size_t *t) { *f = total - used; *t = total; return 0; }
int cuMemAlloc_v2(uint64_t *p, size_t s) { if (used + s > total) return 2; used += s; *p = 4096 + used; return 0; }
int cuMemsetD8_v2(uint64_t p, unsigned char v, size_t s) { return 0; }
int cuMemFree_v2(uint64_t p) { used -= (size_t)256 << 20; return 0; }
"""


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


@pytest.fixture(scope="module")
def fake_cuda(tmp_path_factory):
    cc = shutil.which("cc")
    if not cc:
        pytest.skip("needs a C compiler for the fake CUDA library")
    work = tmp_path_factory.mktemp("cuda")
    (work / "fake.c").write_text(FAKE_CUDA)
    lib = work / ("libcuda.dylib" if sys.platform == "darwin" else "libcuda.so")
    subprocess.run([cc, "-shared", "-fPIC", "-o", str(lib), str(work / "fake.c")], check=True)
    return lib


def start(env):
    port = free_port()
    proc = subprocess.Popen(
        [sys.executable, "-u", str(HERE / "server.py")],
        env={**os.environ, "PORT": str(port), **env},
    )
    for _ in range(100):
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{port}/instance", timeout=1)
            break
        except urllib.error.HTTPError:
            break
        except OSError:
            time.sleep(0.05)
    return proc, port


def get(port, path):
    try:
        with urllib.request.urlopen(f"http://127.0.0.1:{port}{path}", timeout=5) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()


def gpu(port):
    return json.loads(get(port, "/gpu")[1])


def open_session(port):
    sock = socket.create_connection(("127.0.0.1", port), timeout=5)
    key = base64.b64encode(os.urandom(16)).decode()
    sock.sendall(
        (
            f"GET /echo HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
        ).encode()
    )
    head = b""
    while b"\r\n\r\n" not in head:
        head += sock.recv(1)
    assert head.startswith(b"HTTP/1.1 101"), head
    return sock


def send_text(sock, text):
    data, mask = text.encode(), os.urandom(4)
    masked = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
    sock.sendall(bytes([0x81, 0x80 | len(data)]) + mask + masked)
    first, second = sock.recv(2)
    return sock.recv(second & 127).decode()


def close(sock):
    sock.sendall(bytes([0x88, 0x80]) + os.urandom(4))
    sock.recv(16)
    sock.close()


def test_a_session_holds_gpu_memory_and_returns_it(fake_cuda):
    proc, port = start({"CUDA_LIBRARY": str(fake_cuda), "SESSION_GPU_MIB": "256"})
    try:
        assert get(port, "/health")[0] == 200
        idle = gpu(port)
        assert idle["ok"] and idle["name"] == "Fake L40S" and idle["held_mib"] == 0
        sock = open_session(port)
        busy = gpu(port)
        assert busy["held_mib"] == 256 and busy["free_mib"] == idle["free_mib"] - 256
        assert send_text(sock, "w0-echo-tag") == "w0-echo-tag"
        close(sock)
        for _ in range(50):
            after = gpu(port)
            if after["held_mib"] == 0:
                break
            time.sleep(0.05)
        assert after["held_mib"] == 0 and after["free_mib"] == idle["free_mib"]
        assert after["sessions"] == 1
    finally:
        proc.terminate()
        proc.wait(5)


def test_no_gpu_fails_health_unless_optional(tmp_path):
    missing = str(tmp_path / "no-libcuda.so")
    proc, port = start({"CUDA_LIBRARY": missing})
    try:
        assert get(port, "/health")[0] == 503
        assert get(port, "/gpu")[0] == 503
    finally:
        proc.terminate()
        proc.wait(5)
    proc, port = start({"CUDA_LIBRARY": missing, "GPU_FIXTURE_OPTIONAL": "1"})
    try:
        assert get(port, "/health")[0] == 200
        sock = open_session(port)
        assert send_text(sock, "hello") == "hello"
        close(sock)
    finally:
        proc.terminate()
        proc.wait(5)
