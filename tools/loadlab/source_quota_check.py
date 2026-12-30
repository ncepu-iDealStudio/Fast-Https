"""Verify source attribution and location quotas with gentle loopback traffic.

Run from the checkout root; uses only temporary configuration and local
recorder. The second loopback address is the explicitly declared test peer.
"""
import argparse
from contextlib import contextmanager
from datetime import datetime
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import shutil
import subprocess as sp
import tempfile
import threading
import time

from rewrite_check import append, command, free_port, wait_ready

DIRECT = "127.0.0.1"
TRUSTED = "127.0.0.2"
USER_A = "192.0.2.10"
USER_B = "192.0.2.11"
DATA = '<script type="application/json">{}</script>'


@contextmanager
def process(args, output, **opts):
    with output.open("w") as log:
        proc = sp.Popen(args, stdout=log, stderr=sp.STDOUT, **opts)
        try:
            yield proc
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(6)
                except sp.TimeoutExpired:
                    proc.kill()
                    proc.wait()


def run(root):
    root.mkdir(parents=True)
    received = {}
    lock = threading.Lock()

    class Origin(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *_):
            pass

        def do_POST(self):
            data = self.rfile.read(min(4096, int(self.headers.get("Content-Length", 0))))
            receipt = dict(id=self.headers.get("X-Case"), path=self.path,
                           xff=self.headers.get("X-Forwarded-For"),
                           sha256=hashlib.sha256(data).hexdigest())
            with lock:
                received.setdefault(receipt["id"], []).append(receipt)
                append(root / "backend.jsonl", receipt)
            self.send_response(200)
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"OK")

    with tempfile.TemporaryDirectory(prefix="fasthttps-source-quota-") as tmp, ThreadingHTTPServer((DIRECT, 0), Origin) as origin:
        scratch = Path(tmp)
        binary = scratch / "fast-https"
        command("go", "build", "-tags=loadlab", "-o", binary, ".")
        command("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost",
                "-keyout", scratch / "key.pem", "-out", scratch / "cert.pem")
        append(root / "build.jsonl", dict(sha=command("git", "rev-parse", "HEAD"), dirty=command("git", "status", "--porcelain"),
               version=command(binary, "version", cwd=scratch), go=command("go", "version"),
               binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(), started=datetime.now().astimezone().isoformat()))
        worker = threading.Thread(target=origin.serve_forever, daemon=True)
        worker.start()
        try:
            for mode in ("disabled", "monitor", "enforce"):
                home = scratch / mode
                cfg_dir = home / "config"
                (cfg_dir / "conf.d").mkdir(parents=True)
                shutil.copy("config/mime.json", cfg_dir)
                for part in ("key.pem", "cert.pem"):
                    shutil.copy(scratch / part, cfg_dir)
                cfg = json.loads(Path("config/fast-https.json").read_text())
                cfg.pop("cache", None)
                cfg["acme"] = {"enabled": False}
                cfg["waf"] = dict(mode=mode, detectors=["xss", "cmdi"], block_threshold=50, log_threshold=25)
                cfg["proxy"].update(trusted_proxies=[TRUSTED + "/32"], set_real_ip_from=[TRUSTED + "/32"],
                                    real_ip_header="X-Forwarded-For")
                hp, tp = free_port(), free_port()
                while tp == hp:
                    tp = free_port()
                proxy = dict(type="proxy", proxy_pass=f"http://{DIRECT}:{origin.server_port}", appfirewall=["xss", "cmdi"])
                site = dict(listen=[hp, f"{tp} ssl h2"], server_name="localhost", ssl_certificate="./cert.pem",
                            ssl_certificate_key="./key.pem", location=[
                                dict(url="/note", **proxy), dict(url="/quota", limit={"rate": 1, "mem": 1}, **proxy)])
                chunks = [json.dumps(x, sort_keys=True).encode() for x in (cfg, site)]
                (cfg_dir / "fast-https.json").write_bytes(chunks[0])
                (cfg_dir / "conf.d/site.json").write_bytes(chunks[1])
                append(root / "fixtures.jsonl", dict(mode=mode, config=cfg, site=site, sha=[hashlib.sha256(x).hexdigest() for x in chunks]))
                safe = home / "logs/safe.log"
                with process([binary, "start"], root / f"{mode}.log", cwd=home,
                             env={**os.environ, "FASTHTTPS_FOREGROUND": "1"}) as app:
                    wait_ready(app, hp)
                    wait_ready(app, tp)
                    for proto, port in (("1.1", hp), ("2", tp)):
                        def send(case, path, peer, label, status):
                            key = f"{mode}/{proto}/{case}"
                            before = safe.stat().st_size if safe.exists() else 0
                            start = time.time()
                            flags = ["--cacert", str(cfg_dir / "cert.pem")] if proto == "2" else []
                            reply = command("curl", "-q", "-sS", "--max-time", "3", "--noproxy", "*", "--interface", peer,
                                            "--resolve", f"localhost:{port}:{DIRECT}", "--http" + proto, *flags,
                                            "-H", f"X-Case: {key}", "-H", f"X-Forwarded-For: {label}",
                                            "-H", "Content-Type: text/plain", "--data-binary", DATA,
                                            "-w", "\n%{response_code} %{http_version}",
                                            f"{'https' if proto == '2' else 'http'}://localhost:{port}{path}")
                            response, line = reply.rsplit("\n", 1)
                            code, ver = line.split()
                            with lock:
                                receipts = list(received.get(key, []))
                            events = [json.loads(x) for x in safe.read_bytes()[before:].splitlines()] if safe.exists() else []
                            end = time.time()
                            effective = label if peer == TRUSTED else DIRECT
                            expected_xff = f"{label}, {TRUSTED}" if peer == TRUSTED else DIRECT
                            row = dict(id=key, mode=mode, protocol=ver, status=int(code), response=response,
                                       expected_status=status, peer=peer, source=effective, events=events,
                                       origin=receipts, started=start, ended=end)
                            append(root / "results.jsonl", row)
                            if ver != proto or int(code) != status:
                                raise AssertionError(f"{key}: expected {proto} {status}, got {line}")
                            if status == 429:
                                if receipts or len(events) != 1 or events[0].get("reject_reason") != "location_limit" or events[0].get("remote_addr") != effective:
                                    raise AssertionError(f"{key}: expected location rejection attributed to {effective}")
                            else:
                                expected = dict(id=key, path=path, xff=expected_xff, sha256=hashlib.sha256(DATA.encode()).hexdigest())
                                if response != "OK" or receipts != [expected]:
                                    raise AssertionError(f"{key}: origin receipt mismatch")
                                if mode == "disabled":
                                    if events:
                                        raise AssertionError(f"{key}: no WAF event expected")
                                elif (len(events) != 1 or events[0].get("remote_ip") != effective or
                                      events[0].get("action") != "document_rechecked" or events[0].get("blocked") is not False):
                                    raise AssertionError(f"{key}: expected benign recheck attributed to {effective}")
                            return int(start), int(end)

                        send("direct", "/note", DIRECT, USER_A, 200)
                        send("trusted", "/note", TRUSTED, USER_A, 200)
                        # Request boundary test only: three tiny ordinary requests,
                        # then wait until a new window. Never loop or load-test.
                        time.sleep(1.02 - time.time() % 1)
                        window = int(time.time())
                        for case, user, status in (("a-first", USER_A, 200), ("b-first", USER_B, 200), ("a-over", USER_A, 429)):
                            if send(case, "/quota", TRUSTED, user, status) != (window, window):
                                raise RuntimeError(f"{mode}/{proto}: test crossed the quota second")
                        time.sleep(max(0.02, window + 1.03 - time.time()))
                        first, _ = send("a-next", "/quota", TRUSTED, USER_A, 200)
                        if first <= window:
                            raise RuntimeError("did not reach next quota window")
                if safe.exists():
                    shutil.copy(safe, root / f"{mode}.jsonl")
        finally:
            origin.shutdown()
            worker.join(timeout=3)
    append(root / "end.jsonl", dict(ended=datetime.now().astimezone().isoformat(), requests=36))
    print("36 controls verified: attribution, independent quota keys and next-window recovery")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new evidence directory")
    run(parser.parse_args().output.resolve())
