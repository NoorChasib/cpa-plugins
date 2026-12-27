#!/usr/bin/env python3
"""Test signed feed discovery and rejection through the real Sparkle framework."""
import http.server
import pathlib
import subprocess
import sys
import threading
from urllib.parse import urlsplit

probe, bundle, feed = sys.argv[1:]
signed = pathlib.Path(feed).read_bytes()
# Same valid XML, different signed bytes. A parser accepting it isn't sufficient.
altered = signed.replace(b"</channel>", b" </channel>", 1)
if signed == altered:
    raise SystemExit("Could not alter the signed feed")
fixtures = {"/valid.xml": signed, "/invalid.xml": altered}
delivered = {path: threading.Event() for path in fixtures}


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        path = urlsplit(self.path).path
        if path not in fixtures:
            self.send_error(404)
            return
        content = fixtures[path]
        self.send_response(200)
        self.send_header("Content-Type", "application/xml")
        self.send_header("Content-Length", str(len(content)))
        self.end_headers()
        self.wfile.write(content)
        self.wfile.flush()
        delivered[path].set()

    def log_message(self, *args):
        pass


with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        for mode in ["valid", "invalid"]:
            path = f"/{mode}.xml"
            delivered[path].clear()
            subprocess.run([probe, str(pathlib.Path(bundle).resolve()),
                            f"http://127.0.0.1:{server.server_port}{path}", mode],
                           check=True, timeout=45)
            if not delivered[path].wait(timeout=1):
                raise SystemExit(f"Probe finished without receiving {path}")
    finally:
        server.shutdown()
