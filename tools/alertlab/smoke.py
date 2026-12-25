"""用真实 Monitor 和 Agent、本机模拟 /runtime 和飞书接收器演练事故生命周期。"""
import argparse
from contextlib import ExitStack, closing
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, HTTPServer
import io
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import threading
import time

from receiver import receiver


class Runtime(BaseHTTPRequestHandler):
    timeout = 2
    healthy = threading.Event()

    def log_message(self, *args):
        pass

    def do_GET(self):
        if not self.healthy.is_set():
            self.send_error(503)
            return
        now = datetime.now(timezone.utc).isoformat()
        raw = json.dumps(dict(schema_version="1", observed_at=now, requests=dict(total=1),
                              server=dict(state="running", pid=os.getpid(), started_at="lab"))).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


def stop(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


def run(bundle):
    def executable(name):
        return bundle / (name + (".exe" if os.name == "nt" else ""))

    with tempfile.TemporaryDirectory() as tmp, ExitStack() as stack:
        root = Path(tmp)
        output = io.StringIO()
        Runtime.healthy.clear()
        runtime = HTTPServer(("127.0.0.1", 0), Runtime)
        robot = receiver(0, output)
        for server in (runtime, robot):
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            stack.callback(server.server_close)
            stack.callback(thread.join)
            stack.callback(server.shutdown)
        url = f"http://127.0.0.1:{runtime.server_port}/runtime"
        (root / "monitor.json").write_text(json.dumps(dict(
            snapshot_url=url, interval="1s", timeout="700ms", service_intent="running",
            port_probe=False, stuck_hint=False)))
        (root / "agent.json").write_text(json.dumps(dict(
            alert_channel="local", alert_local_port=robot.server_port, runtime_url=url,
            fast_https_bin=str(root / "unused"))))
        env = {k: v for k, v in os.environ.items() if not k.startswith("FASTHTTPS_")}

        def start(name):
            child = subprocess.Popen([executable(name), "-config", name + ".json"], cwd=root, env=env)
            stack.callback(stop, child)
            return child

        monitor = start("monitor")
        agent = start("agent")
        db = root / "state/agent/agent.db"
        begin = time.monotonic()

        def wait_for(phases, timeout):
            end = time.monotonic() + timeout
            while time.monotonic() < end:
                if monitor.poll() is not None or agent.poll() is not None:
                    raise RuntimeError("测试进程提前退出")
                if db.exists():
                    with closing(sqlite3.connect(db)) as conn:
                        if conn.execute("SELECT 1 FROM sqlite_master WHERE name='agent_alert'").fetchone():
                            rows = conn.execute("SELECT incident,phase,status,attempts FROM agent_alert ORDER BY id").fetchall()
                            if [(r[1],r[2],r[3]) for r in rows] == [(p,"sent",1) for p in phases]:
                                print(round(time.monotonic()-begin, 2), rows, flush=True)
                                return rows[0][0]
                time.sleep(.2)
            raise RuntimeError("通知超时或存在重复投递")

        incident = wait_for(["initial"], 20)
        stop(agent)
        agent = start("agent")
        wait_for(["initial", "escalated"], 80)
        Runtime.healthy.set()
        wait_for(["initial", "escalated", "recovered"], 20)
        messages = [json.loads(line)["id"] for line in output.getvalue().splitlines()]
        if messages != [incident+"."+phase for phase in ("initial","escalated","recovered")]:
            raise RuntimeError("接收记录不一致")
        result = subprocess.check_output([executable("fast-https"), "agent", "audit",
                                          "--kind", "alert", "--json"], cwd=root, env=env, timeout=8)
        if result.count(incident.encode()) != 3 or b"127.0.0.1" in result:
            raise RuntimeError("审计记录不符")
        print("PASS", messages)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path)
    run(parser.parse_args().bundle.resolve())
