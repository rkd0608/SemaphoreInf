from __future__ import annotations

import json
import sys
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import engine_smoke  # noqa: E402


def serve(health: int, completion: dict | None, status: int = 200):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            self.send_response(health if self.path == "/health" else 404)
            self.end_headers()

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert body["model"] == "semafore-smoke" and body["max_tokens"] == 8
            data = json.dumps(completion).encode()
            self.send_response(status)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

    server = HTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server, f"http://127.0.0.1:{server.server_port}"


@pytest.mark.parametrize(
    "health,completion,status,ok",
    [
        (200, {"choices": [{"text": " Paris"}]}, 200, True),
        (503, None, 200, False),
        (200, {"choices": [{"text": "  "}]}, 200, False),
        (200, {"error": "boom"}, 500, False),
        (200, {"choices": []}, 200, False),
    ],
)
def test_check(health, completion, status, ok):
    server, base = serve(health, completion, status)
    try:
        report = engine_smoke.check(base, "", engine_smoke.SERVED_NAME)
    finally:
        server.shutdown()
    assert report["ok"] is ok
    assert len(report["probes"]) == (1 if health != 200 else 2)


def test_unreachable_engine_fails():
    report = engine_smoke.check("http://127.0.0.1:9", "", "m")
    assert report["ok"] is False and report["probes"][0]["status"] == 0


def test_docker_command_uses_the_pinned_image_and_refuses_unpublished():
    catalog = engine_smoke.load_catalog()
    entry = engine_smoke.engine(catalog, "vllm@0.35-cu13")
    command = engine_smoke.docker_command(entry, "/srv/qwen")
    assert entry["image"] in command and "/srv/qwen:/model:ro" in command
    assert "127.0.0.1:8000:8000" in command
    with pytest.raises(SystemExit, match="no published image"):
        engine_smoke.docker_command(engine_smoke.engine(catalog, "vllm@0.32-cu129"), "/srv/qwen")
    with pytest.raises(SystemExit, match="absolute"):
        engine_smoke.docker_command(entry, "weights")
    with pytest.raises(SystemExit, match="unknown engine"):
        engine_smoke.engine(catalog, "vllm@latest")
