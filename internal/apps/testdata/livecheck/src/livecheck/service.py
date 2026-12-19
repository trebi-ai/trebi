"""A service that answers its health path."""

import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Handler(BaseHTTPRequestHandler):
    """Answers the health path with 200."""

    health: str = ""

    def do_GET(self) -> None:
        if self.path != self.health:
            self.send_error(404)
            return
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"ok")


def main() -> None:
    port = int(os.environ["PORT"])
    Handler.health = os.environ["TREBI_APP_BASE"] + "healthz"
    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    print(f"listening on port {port}", flush=True)
    server.serve_forever()
