"""Linux 隔离负载实验。只允许回环请求，每次在新目录运行一个站点。"""
import argparse
import asyncio
import collections
import contextlib
import datetime
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import tempfile
import time


def phases(site):
    # 目标请求数/秒。代理突发叠加短时慢响应和 503，持续故障另测。
    profile = [("idle", 6, 0), ("step1", 8, 30), ("step2", 8, 60),
               ("step3", 8, 120), ("burst", 3, 180), ("steady", 65, 60)]
    if site == "proxy":
        profile += [("control", 8, 120), ("fault", 12, 120), ("recover", 9, 60)]
    return profile


def validate_counts(site, phase, counts):
    total = next(seconds * rate for name, seconds, rate in phases(site) if name == phase)
    errors = total // 5 if site == "proxy" and phase in ("burst", "fault") else 0
    expected = {"200": total - errors} if total else {}
    if errors:
        expected["503"] = errors
    if {str(k): v for k, v in counts.items()} != expected:
        raise ValueError(f"{site}/{phase} 响应计数不符，预期 {expected}，实际 {counts}")


def window(data):
    rates = (data.get("rates") or {}) if data.get("collection") == "ok" else {}
    latency = rates.get("latency") or {}
    proc = data.get("process") or {}
    if proc.get("state") != "alive":
        proc = {}
    return dict(instance=proc.get("identity"), rss=proc.get("memory_bytes"),
                qps=rates.get("qps"), responses=rates.get("completed_responses"),
                in_bps=rates.get("in_bytes_per_second"), out_bps=rates.get("out_bytes_per_second"),
                error_ratio=rates.get("http_5xx_ratio"), samples=latency.get("samples"),
                p50=latency.get("p50_le_ms"), p95=latency.get("p95_le_ms"),
                p99=latency.get("p99_le_ms"),
                overflow=bool(latency.get("samples") and latency.get("max_finite_ms")
                              and "p95_le_ms" not in latency))


def available_bytes():
    for line in Path("/proc/meminfo").read_text().splitlines():
        if line.startswith("MemAvailable:"):
            return int(line.split()[1]) * 1024
    return None


def cpu_seconds(pid):
    fields = Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()
    return (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")


async def local_get(port, path):
    async with asyncio.timeout(2):
        reader, writer = await asyncio.open_connection("127.0.0.1", port)
        try:
            writer.write(f"GET {path} HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n".encode())
            await writer.drain()
            status = int((await reader.readline()).split()[1])
            while await reader.read(16384):
                pass
            return status
        finally:
            writer.close()
            try:
                await writer.wait_closed()
            except OSError:
                pass


async def backend(reader, writer):
    try:
        header = await asyncio.wait_for(reader.readuntil(b"\r\n\r\n"), 2)
        path = header.split()[1]
        if path in (b"/slow", b"/error"):
            await asyncio.sleep(.035)
        status = b"503 Unavailable" if path == b"/error" else b"200 OK"
        writer.write(b"HTTP/1.1 " + status + b"\r\nContent-Length: 1024\r\nConnection: close\r\n\r\n" + b"x"*1024)
        await writer.drain()
    except (OSError, asyncio.IncompleteReadError, TimeoutError):
        pass
    finally:
        writer.close()
        try:
            await writer.wait_closed()
        except OSError:
            pass


async def load(site, phase, seconds, rate, start):
    counts = collections.Counter()
    async def request(i):
        path = "/index.txt"
        if site == "proxy" and phase in ("burst", "fault"):
            path = "/error" if i % 5 == 0 else "/slow"
        try:
            counts[await local_get(18989, path)] += 1
        except (OSError, TimeoutError, IndexError, ValueError):
            counts["failed"] += 1
    async with asyncio.TaskGroup() as group:
        for i in range(seconds * rate):
            due = start + i / rate
            await asyncio.sleep(max(0, due - time.monotonic()))
            if time.monotonic() - due > .1:
                counts["skipped"] += 1
                continue
            group.create_task(request(i))
        await asyncio.sleep(max(0, start + seconds - time.monotonic()))
    return dict(counts)


def stop(child):
    if child.poll() is None:
        child.terminate()
        try:
            child.wait(timeout=8)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait()


def prepare(root, bundle, site, upstream):
    config = root / "config"
    (config / "conf.d").mkdir(parents=True)
    (config / "mime.json").write_bytes((bundle / "mime.json").read_bytes())
    (config / "fast-https.json").write_text(json.dumps({
        "security": {"host_check": "off"}, "waf": {"mode": "disabled"},
        "http": {"include": ["./conf.d"], "default_type": "application/octet-stream",
                 "servers_limit": {"max_header_size": 4096, "max_body_size": 524288,
                                   "limit": 0, "burst": 0}},
        "acme": {"enabled": False}
    }))
    (root / "site").mkdir()
    (root / "site/index.txt").write_bytes(b"a"*4096)
    location = (dict(type="local", root="./site", index=["index.txt"]) if site == "static"
                else dict(type="proxy", proxy_pass=f"http://127.0.0.1:{upstream}"))
    (config / "conf.d/site.json").write_text(json.dumps(dict(
        listen=[18989], server_name="localhost", location=[dict(url="/", **location)])))
    (config / "monitor.json").write_text(json.dumps(dict(
        interval="1s", timeout="700ms", port_probe=False, stuck_hint=False, service_intent="unknown")))
    (root / "agent.json").write_text(json.dumps(dict(fast_https_bin=str(bundle/"fast-https"))))


async def experiment(bundle, site, output):
    with tempfile.TemporaryDirectory(prefix="fast-https-load-") as temp, contextlib.ExitStack() as stack:
        root = Path(temp)
        upstream = await asyncio.start_server(backend, "127.0.0.1", 0)
        stack.callback(upstream.close)
        prepare(root, bundle, site, upstream.sockets[0].getsockname()[1])
        env = {k: v for k, v in os.environ.items() if not k.startswith("FASTHTTPS_")}
        env["FASTHTTPS_FOREGROUND"] = "1"
        def launch(name, *args):
            child = subprocess.Popen([bundle/name, *args], cwd=root, env=env, stdout=subprocess.DEVNULL)
            stack.callback(stop, child)
            return child
        server = launch("fast-https", "start")
        for _ in range(60):
            if server.poll() is not None:
                raise RuntimeError("实验服务启动失败")
            if (root/"fast-https.pid").exists():
                try:
                    if await local_get(18989, "/index.txt") == 200:
                        break
                except OSError:
                    pass
            await asyncio.sleep(.1)
        else:
            raise RuntimeError("测试站点未就绪")
        if json.loads((root/"fast-https.pid").read_text())["pid"] != server.pid:
            raise RuntimeError("服务进程不匹配")
        monitor = launch("monitor")
        agent = launch("agent")
        latest = root/"logs/monitor/latest.json"
        await asyncio.sleep(2.3)
        origin = time.time()
        last = None
        for phase, seconds, rate in phases(site):
            begin = time.monotonic()
            wall = time.time()
            cpu = [cpu_seconds(p.pid) for p in (monitor, agent)]
            worker = asyncio.create_task(load(site, phase, seconds, rate, begin))
            while not worker.done():
                try:
                    sample = json.loads(latest.read_text())
                except (FileNotFoundError, json.JSONDecodeError):
                    await asyncio.sleep(.04)
                    continue
                at = datetime.datetime.fromisoformat(sample["sampled_at"]).timestamp()
                if at >= origin and at != last:
                    if sample.get("server", {}).get("pid") != server.pid:
                        raise RuntimeError("管理快照缺失或目标实例已变更")
                    last = at
                    row = window(sample)
                    row.update(site=site, phase=phase, second=round(at-origin, 4),
                               elapsed=round(at-wall, 4), available=available_bytes(),
                               lag_ms=round(1000*(time.time()-at), 2))
                    output.write(json.dumps(row, separators=(",", ":"))+"\n")
                    output.flush()
                await asyncio.sleep(.04)
            counts = await worker
            usage = [round(cpu_seconds(p.pid)-old, 3) for p, old in zip((monitor, agent), cpu)]
            print(site, phase, counts, "monitor/agent cpu seconds", usage, flush=True)
            validate_counts(site, phase, counts)
            if phase in ("steady", "fault"):
                result = subprocess.check_output([bundle/"fast-https", "agent", "metrics", "--json"],
                                                  cwd=root, env=env, timeout=4)
                metrics = json.loads(result)["data"]
                if metrics.get("monitor_status")!="fresh" or not metrics.get("rates",{}).get("latency"):
                    raise RuntimeError("Agent 未读到有效的窗口延迟")
                print(site, phase, "CLI", metrics["rates"], flush=True)
            output.write(json.dumps(dict(site=site, phase=phase, done=True, counts=counts,
                                         monitor_cpu_s=usage[0], agent_cpu_s=usage[1]))+"\n")
            output.flush()


async def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path, help="仅含实验二进制和无密钥配置的目录")
    parser.add_argument("output", type=Path, help="新建采样 JSONL 文件，不覆盖已有文件")
    args = parser.parse_args()
    if os.geteuid() == 0:
        parser.error("请以普通用户运行")
    for sig in (signal.SIGTERM, signal.SIGHUP):
        asyncio.get_running_loop().add_signal_handler(sig, asyncio.current_task().cancel)
    host = subprocess.check_output([args.bundle.resolve()/"fast-https", "--loadlab-host"],
                                   text=True, timeout=4).strip()
    if host != "127.0.0.1":
        parser.error("需要仅监听回环地址的 loadlab 实验构建")
    for port in (9088, 9089, 18989):
        with socket.socket() as s:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            s.bind(("0.0.0.0", port))
    with args.output.open("x") as output:
        for site in ("static", "proxy"):
            await experiment(args.bundle.resolve(), site, output)


if __name__ == "__main__":
    asyncio.run(main())
