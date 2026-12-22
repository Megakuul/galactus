"""Stand-ins for the Caddy checks in nix/tests/galactus.nix (stdlib only).

  ui <port> <log>              HTTP backend in place of galactusd: echoes Host
                               and X-Forwarded-For, serves /sse (one event,
                               then a long pause) and /ws (WebSocket upgrade,
                               then echoes raw bytes).
  ask <port> <log> [upstream]  Caddy's on_demand_tls ask endpoint. Approves
                               hosts starting with "allowed-"; everything else
                               is forwarded to <upstream> (galactusd's real
                               endpoint) or refused. Logs every question.
  ws <host> <path>             WebSocket client through Caddy on 127.0.0.1:443.
"""

import base64
import hashlib
import os
import socket
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def log(path, line):
    with open(path, "a") as f:
        f.write(line + "\n")


def serve(port, handler):
    ThreadingHTTPServer(("127.0.0.1", port), handler).serve_forever()


def ui(port, logfile):
    class H(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def do_GET(self):
            host = self.headers.get("Host", "")
            xff = self.headers.get("X-Forwarded-For", "")
            log(logfile, f"{host} {self.path} xff={xff}")
            if self.path == "/sse":
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Cache-Control", "no-cache")
                self.send_header("Connection", "close")
                self.end_headers()
                self.wfile.write(b"data: first\n\n")
                self.wfile.flush()
                time.sleep(30)
                self.wfile.write(b"data: second\n\n")
                self.close_connection = True
                return
            if self.path == "/ws":
                key = self.headers.get("Sec-WebSocket-Key", "")
                accept = base64.b64encode(
                    hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()
                ).decode()
                self.send_response(101)
                self.send_header("Upgrade", "websocket")
                self.send_header("Connection", "Upgrade")
                self.send_header("Sec-WebSocket-Accept", accept)
                self.end_headers()
                self.wfile.flush()
                while True:
                    data = self.connection.recv(4096)
                    if not data:
                        break
                    self.connection.sendall(data)
                self.close_connection = True
                return
            body = f"host={host} xff={xff} path={self.path}\n".encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    serve(port, H)


def ask(port, logfile, upstream=None):
    class H(BaseHTTPRequestHandler):
        def do_GET(self):
            q = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query)
            domain = q.get("domain", [""])[0]
            if domain.startswith("allowed-"):
                code, how = 200, "approved"
            elif upstream:
                url = upstream + "?domain=" + urllib.parse.quote(domain)
                try:
                    code = urllib.request.urlopen(url, timeout=5).status
                except urllib.error.HTTPError as e:
                    code = e.code
                except Exception as e:  # galactusd down: refuse
                    code = 599
                    log(logfile, f"upstream error {e}")
                how = f"forwarded {code}"
                code = 200 if 200 <= code < 300 else 403
            else:
                code, how = 403, "refused"
            log(logfile, f"ask domain={domain} {how}")
            self.send_response(code)
            self.send_header("Content-Length", "0")
            self.end_headers()

    serve(port, H)


def ws(host, path):
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE
    ctx.set_alpn_protocols(["http/1.1"])
    s = ctx.wrap_socket(socket.create_connection(("127.0.0.1", 443), timeout=10), server_hostname=host)
    key = base64.b64encode(os.urandom(16)).decode()
    s.sendall(
        (
            f"GET {path} HTTP/1.1\r\nHost: {host}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
        ).encode()
    )
    buf = b""
    while b"\r\n\r\n" not in buf:
        chunk = s.recv(4096)
        if not chunk:
            break
        buf += chunk
    head, _, rest = buf.partition(b"\r\n\r\n")
    if not head.startswith(b"HTTP/1.1 101"):
        sys.exit(f"no upgrade: {head!r}")
    msg = b"ping-through-proxy\n"
    s.sendall(msg)
    got = rest
    while not got.endswith(b"\n"):
        chunk = s.recv(4096)
        if not chunk:
            break
        got += chunk
    if got != msg:
        sys.exit(f"echo mismatch: {got!r}")
    print("websocket ok")


if __name__ == "__main__":
    role, args = sys.argv[1], sys.argv[2:]
    if role == "ui":
        ui(int(args[0]), args[1])
    elif role == "ask":
        ask(int(args[0]), args[1], args[2] if len(args) > 2 else None)
    elif role == "ws":
        ws(args[0], args[1])
    else:
        sys.exit(f"unknown role {role}")
