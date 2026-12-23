"""Exercise the tunnel Caddyfile on loopback with synthetic HTTP addresses only."""
import argparse
import http.client
import http.server
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import threading
import time


class Echo(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        body = json.dumps({k.lower(): self.headers.get_all(k) for k in self.headers}).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def fetch(port, path, forwarded, source="127.0.0.1"):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=3, source_address=(source, 0))
    try:
        conn.putrequest("GET", path, skip_host=True)
        conn.putheader("Host", "test.example.org:8443")
        for value in forwarded:
            conn.putheader("X-Forwarded-For", value)
        for field in ["X-Real-IP", "CF-Connecting-IP", "True-Client-IP", "X-Client-IP"]:
            conn.putheader(field, "10.72.0.1" if field == "X-Real-IP" else "192.0.2.99")
        conn.putheader("Forwarded", "for=192.0.2.9")
        conn.putheader("X-Forwarded-Host", "invalid.example")
        conn.putheader("X-Forwarded-Proto", "http")
        conn.endheaders()
        res = conn.getresponse()
        assert res.status == 200, (path, res.status)
        return json.loads(res.read())
    finally:
        conn.close()


def test(caddy, upstream, home, enabled):
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    template = Path(__file__).with_name("Caddyfile").read_text()
    mode = "s/#xff# //" if enabled else "/#xff# /d"
    config = subprocess.check_output(["sed", "-e", mode], input=template, text=True)
    config = (config.replace("__EDGE_PORT__", str(port)).replace("__UPSTREAM_PORT__", str(upstream))
              .replace("unix//run/sub2-personal/portal.sock", f"unix/{home}/unused.sock"))
    proc = subprocess.Popen([caddy, "run", "--config", "-", "--adapter", "caddyfile"],
                            env=dict(os.environ, HOME=home), stdin=subprocess.PIPE,
                            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    try:
        proc.stdin.write(config)
        proc.stdin.close()
        for _ in range(80):
            if proc.poll() is not None:
                raise RuntimeError(proc.stderr.read())
            try:
                with socket.create_connection(("127.0.0.1", port), timeout=1):
                    break
            except OSError:
                time.sleep(.05)
        if not enabled:
            headers = fetch(port, "/v1/models", ["203.0.113.7"])
            assert headers["x-forwarded-for"] == ["127.0.0.1"]
            print("PASS default mode does not trust incoming XFF")
            return
        for path in ["/v1/models", "/api/v1/auth/me", "/dashboard"]:
            for chain, source, expected in [
                (["203.0.113.7"], "127.0.0.1", "203.0.113.7"),
                (["10.72.2.3, 198.51.100.8, 203.0.113.7"], "127.0.0.1", "203.0.113.7"),
                (["198.51.100.8", "192.0.2.11, 2001:db8::8"], "127.0.0.1", "2001:db8::8"),
                ([], "127.0.0.1", "127.0.0.1"),
                (["198.51.100.8"], "127.0.0.2", "127.0.0.2"),
            ]:
                headers = fetch(port, path, chain, source)
                assert headers["x-forwarded-for"] == headers["x-real-ip"] == [expected], headers
                assert not {"cf-connecting-ip", "true-client-ip", "x-client-ip", "forwarded"} & headers.keys()
                assert headers["x-forwarded-proto"] == ["https"]
                assert headers["x-forwarded-host"] == ["test.example.org:8443"]
        print("PASS strict mode strips conflicting headers and verifies IPv4, IPv6, duplicate, missing and untrusted XFF")
    finally:
        proc.terminate()
        proc.wait(timeout=5)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--caddy", default="caddy")
    args = parser.parse_args()
    with http.server.HTTPServer(("127.0.0.1", 0), Echo) as target, tempfile.TemporaryDirectory() as home:
        threading.Thread(target=target.serve_forever, daemon=True).start()
        try:
            for enabled in [False, True]:
                test(args.caddy, target.server_port, home, enabled)
        finally:
            target.shutdown()
