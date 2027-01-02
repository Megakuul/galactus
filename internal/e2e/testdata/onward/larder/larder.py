"""What is in the larder. See README.md."""

import argparse
import json
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))


class Larder:
    def __init__(self, path):
        self.path = path
        self.lock = threading.Lock()

    def load(self):
        if not os.path.exists(self.path):
            return []
        with open(self.path, encoding="utf-8") as f:
            return json.load(f)

    def save(self, items):
        tmp = self.path + ".tmp"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(items, f, ensure_ascii=False, indent=1)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, self.path)

    def add(self, name, count):
        name = name.strip()
        if not name or len(name) > 60:
            raise ValueError("E2: name")
        if not 0 <= count <= 999:
            raise ValueError("E3: count")
        with self.lock:
            items = self.load()
            for item in items:
                if item["name"].lower() == name.lower():
                    item["count"] = min(999, item["count"] + count)
                    break
            else:
                items.append({"name": name, "count": count})
            items.sort(key=lambda i: i["name"].lower())
            self.save(items)

    def change(self, name, by):
        with self.lock:
            items = self.load()
            for item in items:
                if item["name"] == name:
                    item["count"] = max(0, min(999, item["count"] + by))
                    # Two taps in a row must not be taken for one.
                    time.sleep(0.35)
            self.save(items)

    def remove(self, name):
        with self.lock:
            self.save([i for i in self.load() if i["name"] != name])


def handler(larder):
    class Handler(BaseHTTPRequestHandler):
        def reply(self, status, body, kind="application/json"):
            self.send_response(status)
            self.send_header("Content-Type", kind + "; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.path == "/":
                with open(os.path.join(HERE, "index.html"), "rb") as f:
                    self.reply(200, f.read(), "text/html")
            elif self.path == "/items":
                self.reply(200, json.dumps(larder.load()).encode())
            else:
                self.reply(404, b"{}")

        def do_POST(self):
            try:
                body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
                if self.path == "/add":
                    larder.add(str(body["name"]), int(body["count"]))
                elif self.path == "/change":
                    larder.change(body["name"], int(body["by"]))
                elif self.path == "/remove":
                    larder.remove(body["name"])
                else:
                    return self.reply(404, b"{}")
                self.reply(200, json.dumps(larder.load()).encode())
            except (ValueError, KeyError, TypeError) as err:
                self.reply(400, json.dumps({"error": str(err)}).encode())

        def log_message(self, *args):
            pass

    return Handler


def main():
    p = argparse.ArgumentParser(description="What is in the larder")
    p.add_argument("--port", type=int, default=8321)
    p.add_argument("--data", default="larder.json")
    args = p.parse_args()
    server = ThreadingHTTPServer(("127.0.0.1", args.port), handler(Larder(args.data)))
    print(f"http://127.0.0.1:{args.port}")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
