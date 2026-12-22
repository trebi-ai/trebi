import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

import pytest
from trebi_app import NotifyError, notify


def test_notify_posts_the_notice_with_the_app_token(monkeypatch: pytest.MonkeyPatch) -> None:
    seen: list[tuple[str, str | None, object]] = []

    class Trebi(BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            seen.append((self.path, self.headers["Authorization"], body))
            status, reply = 200, {"items": ["01A"]}
            if body["title"] == "many":
                error = {"code": "rate_limited", "message": "wait", "details": {"retry_after_ms": 5000}}
                status, reply = 429, {"error": error}
            self.send_response(status)
            self.end_headers()
            self.wfile.write(json.dumps(reply).encode())

    server = HTTPServer(("127.0.0.1", 0), Trebi)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    monkeypatch.setenv("TREBI_URL", f"http://127.0.0.1:{server.server_port}")
    monkeypatch.setenv("TREBI_APP_ID", "art_1")
    monkeypatch.setenv("TREBI_APP_TOKEN", "app-token")
    try:
        assert notify(["owner"], "Oil", urgent=True) == ["01A"]
        assert seen == [
            ("/v1/apps/art_1/notify", "Bearer app-token", {"to": ["owner"], "title": "Oil", "urgent": True})
        ]
        with pytest.raises(NotifyError) as many:
            notify(["owner"], "many")
        assert (many.value.code, many.value.retry_after_ms) == ("rate_limited", 5000)
        monkeypatch.delenv("TREBI_APP_TOKEN")
        with pytest.raises(NotifyError):
            notify(["owner"], "Oil")
    finally:
        server.shutdown()
