"""仅在回环地址模拟飞书文本消息接收，演练时不需要机器人凭据。"""
import argparse
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import re
import sys


def receiver(port, output):
    seen = set()

    class Handler(BaseHTTPRequestHandler):
        timeout = 3

        def log_message(self, *args):
            pass

        def do_POST(self):
            key = self.headers.get("X-Alert-ID", "")
            try:
                size = int(self.headers.get("Content-Length", 0))
                if (self.path != "/alerts" or not 0 < size <= 20480 or
                        not re.fullmatch(r"[0-9a-f]{32}\.(initial|escalated|recovered)", key)):
                    raise ValueError
                doc = json.loads(self.rfile.read(size))
                text = doc["content"]["text"]
                if doc["msg_type"] != "text" or not isinstance(text, str):
                    raise ValueError
            except (ValueError, TypeError, KeyError):
                self.send_response(400)
                body = b'{"code":1}'
            else:
                if key not in seen:
                    print(json.dumps({"id": key, "text": text}, ensure_ascii=False),
                          file=output, flush=True)
                    seen.add(key)
                self.send_response(200)
                body = b'{"code":0}'
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    return HTTPServer(("127.0.0.1", port), Handler)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=19091)
    with receiver(parser.parse_args().port, sys.stdout) as server:
        server.serve_forever()
