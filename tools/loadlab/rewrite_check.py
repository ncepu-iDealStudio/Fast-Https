"""Loopback acceptance for normal internal rewrites and destination policy.

From the checkout root: python3 tools/loadlab/rewrite_check.py /tmp/new-results
Requires Go, curl with HTTP/2, and openssl. Writes only new disposable fixtures
and the specified new output directory; does not send attack traffic.
"""
import argparse
import hashlib
import http.server
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess as sp
import tempfile
import threading
import time
from datetime import datetime


def command(*argv, **kwargs):
    run = sp.run(argv, text=True, capture_output=True, **kwargs)
    if run.returncode:
        raise RuntimeError(f"{argv[0]} exit={run.returncode}: {run.stderr.strip()}")
    return run.stdout.strip()


def append(file, value):
    line = json.dumps(value, ensure_ascii=False, sort_keys=True)
    with file.open("a", encoding="utf-8") as out:
        print(line, file=out)
    return line


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_ready(proc, port):
    for _ in range(100):
        if proc.poll() is not None:
            raise RuntimeError(f"Fast-Https stopped: {proc.returncode}")
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=0.1):
                return
        except OSError:
            time.sleep(0.05)
    raise TimeoutError(f"no local listener on {port}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new evidence directory")
    out = parser.parse_args().output.resolve()
    out.mkdir(parents=True)
    seen = {}
    guard = threading.Lock()

    class Origin(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        def log_message(self, *_):
            pass

        def do_GET(self):
            content = self.rfile.read(min(4096, int(self.headers.get("Content-Length", 0))))
            key = self.headers.get("X-Case")
            receipt = dict(path=self.path, method=self.command, sha256=hashlib.sha256(content).hexdigest())
            with guard:
                seen.setdefault(key, []).append(receipt)
                append(out / "origin.jsonl", dict(case=key, **receipt))
            self.send_response(200)
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"OK")

        do_POST = do_GET

    # Each pair isolates what changes: direct vs configured alias, method,
    # detector selection, or media type. No executable content is authored.
    data = '<script type="application/json">{}</script>'
    cases = [
        ("RW-01", "/strict?lang=zh", "", "text/plain", "/strict?lang=zh", 200),
        ("RW-02", "/to-strict?lang=zh", "", "text/plain", "/strict?lang=zh", 200),
        ("RW-03", "/strict", "normal document", "text/plain", None, 405),
        ("RW-04", "/to-strict", "normal document", "text/plain", None, 405),
        ("RW-05", "/to-xss", data, "text/plain", "/inspect", 200),
        ("RW-06", "/inspect", data, "text/html", "/inspect", 200),
        ("RW-07", "/to-xss", data, "text/html", "/inspect", 200),
    ]
    command("go", "version")
    failures = []
    with tempfile.TemporaryDirectory(prefix="fasthttps-rewrite-") as t, http.server.ThreadingHTTPServer(("127.0.0.1", 0), Origin) as origin:
        scratch = Path(t)
        binary = scratch / "fast-https"
        command("go", "build", "-tags=loadlab", "-o", binary, ".")
        append(out / "build.jsonl", dict(sha=command("git", "rev-parse", "HEAD"),
              dirty=command("git", "status", "--porcelain"), go=command("go", "version"),
              timestamp=datetime.now().astimezone().isoformat(),
              binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest()))
        command("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost",
                "-keyout", scratch / "key.pem", "-out", scratch / "cert.pem")
        worker = threading.Thread(target=origin.serve_forever, daemon=True)
        worker.start()
        try:
            for mode in ("disabled", "monitor", "enforce"):
                hp, tp = free_port(), free_port()
                while tp == hp:
                    tp = free_port()
                home = scratch / mode
                cf = home / "config"
                (cf / "conf.d").mkdir(parents=True)
                shutil.copy("config/mime.json", cf)
                for f in ("cert.pem", "key.pem"):
                    shutil.copy(scratch / f, cf)
                cfg = json.loads(Path("config/fast-https.json").read_text())
                cfg.pop("cache", None)
                cfg["acme"] = {"enabled": False}
                cfg["waf"] = {"mode": mode, "block_threshold": 50, "log_threshold": 25, "detectors": ["sqli", "xss", "cmdi"]}
                upstream = f"http://127.0.0.1:{origin.server_port}"
                site = dict(listen=[hp, f"{tp} ssl h2"], server_name="localhost",
                            ssl_certificate="./cert.pem", ssl_certificate_key="./key.pem", location=[
                                dict(url="/strict", type="proxy", proxy_pass=upstream, allow_methods=["GET"], appfirewall=["sqli"]),
                                dict(url="/inspect", type="proxy", proxy_pass=upstream, appfirewall=["xss", "cmdi"]),
                                dict(url="/to-strict", type="rewrite", rewrite="/strict", rewrite_mode="internal", appfirewall=["sqli"]),
                                dict(url="/to-xss", type="rewrite", rewrite="/inspect", rewrite_mode="internal", appfirewall=["sqli"]),
                            ])
                (cf / "fast-https.json").write_text(json.dumps(cfg))
                (cf / "conf.d" / "site.json").write_text(json.dumps(site))
                append(out / "fixtures.jsonl", dict(mode=mode, site=site, config=cfg))
                with (out / (mode + ".log")).open("w") as console:
                    proc = sp.Popen([binary, "start"], cwd=home, stdout=console, stderr=sp.STDOUT,
                                    env={**os.environ, "FASTHTTPS_FOREGROUND": "1"})
                    try:
                        wait_ready(proc, hp)
                        wait_ready(proc, tp)
                        safe = home / "logs/safe.log"
                        for scheme, version, port in (("http", "1.1", hp), ("https", "2", tp)):
                            for case, path, data, media, dest, expect in cases:
                                key = f"{case}/{mode}/{version}"
                                offset = safe.stat().st_size if safe.exists() else 0
                                args = ["curl", "-q", "--silent", "--show-error", "--max-time", "4", "--noproxy", "*",
                                        "--resolve", f"localhost:{port}:127.0.0.1", "--http" + version,
                                        "-H", "X-Case: " + key, "-H", "Content-Type: " + media,
                                        "--write-out", "\n%{response_code} %{http_version}"]
                                if version == "2":
                                    args += ["--cacert", str(scratch / "cert.pem")]
                                if data:
                                    args += ["--data-binary", data]
                                text = command(*args, f"{scheme}://localhost:{port}{path}")
                                response, status_line = text.rsplit("\n", 1)
                                status, proto = status_line.split()
                                status = int(status)
                                events = [json.loads(x) for x in safe.read_bytes()[offset:].splitlines()] if safe.exists() else []
                                with guard:
                                    receipts = seen.get(key, []).copy()
                                control = case in ("RW-06", "RW-07")
                                if control and mode == "enforce":
                                    expect, dest = 403, None
                                expected_event = (
                                    "waf_block" if control and mode == "enforce" else
                                    "waf_monitor" if (control or case == "RW-05") and mode == "monitor" else
                                    "waf_log" if case == "RW-05" and mode == "enforce" else None
                                )
                                expected_receipts = [dict(path=dest, method="POST" if data else "GET",
                                                     sha256=hashlib.sha256(data.encode()).hexdigest())] if dest else []
                                passed = (proto == version and status == expect and receipts == expected_receipts
                                          and (dest is None or response == "OK")
                                          and [x.get("event_type") for x in events] == ([expected_event] if expected_event else [])
                                          and all(x.get("path") == "/inspect" and x.get("blocked") == (status == 403)
                                                  for x in events)
                                          and (case != "RW-05" or mode == "disabled" or
                                               (events and events[0].get("action") == "document_rechecked")))
                                result = dict(case=case, mode=mode, proto=proto, requested_path=path, status=status,
                                              expect=expect, response=response, origin=receipts, events=events, passed=bool(passed))
                                print(append(out / "results.jsonl", result), flush=True)
                                if not passed:
                                    failures.append(key)
                        if safe.exists():
                            shutil.copy(safe, out / (mode + ".jsonl"))
                    finally:
                        if proc.poll() is None:
                            proc.terminate()
                            try:
                                proc.wait(6)
                            except sp.TimeoutExpired:
                                proc.kill()
                                proc.wait()
        finally:
            origin.shutdown()
            worker.join(timeout=3)
    print(f"{len(cases) * 6} controls; failed: {failures}")
    if failures:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
