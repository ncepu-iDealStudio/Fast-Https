"""只读回放隔离实验数据，生成每个站点的候选阈值，不改任何服务配置。"""
import argparse
import json
import math
import statistics
from collections import defaultdict, deque
from pathlib import Path

from run import phases, validate_counts

MIN_COMPLETED = 20
MIN_WINDOWS = 30
COOLDOWN = 12
RECOVERY = 2
MIB = 1024 * 1024


def percentile(values, p):
    ordered = sorted(values)
    if ordered:
        return ordered[math.ceil(len(ordered) * p / 100) - 1]


def valid(r):
    keys = ("qps", "out_bps", "in_bps", "error_ratio", "samples", "responses")
    return (bool(r.get("instance"))
            and all(r.get(k) is not None and math.isfinite(r[k]) and r[k] >= 0 for k in keys)
            and r["error_ratio"] <= 1 and min(r["responses"], r["samples"]) >= MIN_COMPLETED
            and (r.get("overflow") or (r["p95"] is not None and math.isfinite(r["p95"]) and r["p95"] > 0)))


def contiguous(prev, cur):
    return (prev is not None and prev["instance"] == cur["instance"]
            and 0.5 <= cur["second"] - prev["second"] <= 1.5)


def baseline(rows):
    if len({r["site"] for r in rows}) != 1:
        raise ValueError("每次仅接收一个隔离站点的样本")
    # 只用一个连续、健康、无阶段交叉的稳态区间。故障与突发不参与校准。
    best, current = [], []
    for r in rows:
        if (r["phase"] != "steady" or r.get("elapsed", 2) < 1.1 or not valid(r)
                or r["overflow"] or r["error_ratio"] > .01 or r["qps"] <= 0):
            current = []
            continue
        if current and not contiguous(current[-1], r):
            current = []
        current.append(r)
        if len(current) > len(best):
            best = current
    if len(best) < MIN_WINDOWS:
        raise ValueError("需要至少 30 个连续健康的一秒稳态窗口")
    def p95(key):
        return percentile((r[key] for r in best), 95)
    rss = [r["rss"] for r in best if r.get("rss") is not None]
    growth = max(8*MIB, 3*(max(rss)-min(rss))) if len(rss) == len(best) else None
    return dict(site=best[0]["site"], windows=len(best),
                qps=1.5*p95("qps"), out_bps=1.5*p95("out_bps"),
                in_bps=1.5*p95("in_bps"), p95_ms=max(5, 2*p95("p95")),
                error_ratio=max(.05, p95("error_ratio")+.03), rss_growth=growth)


def memory_pressure(history, threshold):
    if threshold is None or len(history) < 3:
        return False
    a, b, c = history
    if any(r.get(k) is None for r in history for k in ("rss", "available")):
        return False
    return (a["rss"] < b["rss"] < c["rss"] and c["rss"]-a["rss"] >= threshold
            and a["available"]-c["available"] >= threshold)


def replay(rows, profile, sustain=3):
    if sustain < 1:
        raise ValueError("确认窗口必须为正数")
    events, history = [], deque(maxlen=3)
    high = good = 0
    active = False
    ready = -math.inf
    prev = None
    for r in rows:
        if r["site"] != profile["site"]:
            raise ValueError("站点与基线不匹配")
        now = r["second"]
        if not contiguous(prev, r):
            history.clear()
            high = good = 0
            if prev is not None and prev["instance"] != r["instance"]:
                active = False
        prev = r
        if not valid(r):
            history.clear()
            high = good = 0
            continue
        history.append(r)
        volume = max(r[k]/profile[k] for k in ("qps", "in_bps", "out_bps") if profile[k] > 0)
        resource = memory_pressure(history, profile["rss_growth"])
        slow = r["overflow"] or r["p95"] > profile["p95_ms"]
        impact = slow or r["error_ratio"] >= profile["error_ratio"]
        # 流量或资源压力必须同时伴随服务质量下降，不能用单一信号触发。
        high = high+1 if (volume >= 1 or resource) and impact else 0
        healthy = (volume < .85 and not resource and not slow and r["error_ratio"] <= .01)
        good = good+1 if healthy else 0
        if not active and high >= sustain and now >= ready:
            events.append(("observe", now))
            ready = now + COOLDOWN
            active = True
        elif active and good >= RECOVERY:
            events.append(("recovered", now))
            active = False
    return events


def evaluate(rows, events):
    # 实验脚本每个站点最多注入一段持续故障。短暂突发属于负例。
    alarms = [t for kind, t in events if kind == "observe"]
    fault = [r for r in rows if r["phase"] == "fault"]
    hits = [t for t in alarms if fault and fault[0]["second"] <= t <= fault[-1]["second"]]
    delay = hits[0]-fault[0]["second"]+fault[0]["elapsed"] if hits else None
    return dict(false_positives=len(alarms)-len(hits), missed=int(bool(fault) and not hits),
                delay_s=round(delay, 3) if delay is not None else None, events=events)


def checked_trace(trace):
    sites = {r["site"] for r in trace}
    if len(sites) != 1 or not sites <= {"static", "proxy"}:
        raise ValueError("需要单个实验站点")
    site = sites.pop()
    rows, markers = [], {}
    it = iter(trace)
    for name, seconds, _ in phases(site):
        start = len(rows)
        for r in it:
            if r["phase"] != name:
                raise ValueError(f"{site}/{name} 阶段顺序错误")
            if r.get("done") is True:
                validate_counts(site, name, r["counts"])
                markers[name] = r
                break
            if rows and r["second"] <= rows[-1]["second"]:
                raise ValueError("采样时间无序")
            rows.append(r)
        if name not in markers or len(rows)-start < seconds-1:
            raise ValueError(f"{site}/{name} 未完成或采样不足")
    if next(it, None) is not None or len({r["instance"] for r in rows}) != 1:
        raise ValueError("重复运行或采样实例不一致")
    return rows, markers


def summarize(trace):
    rows, markers = checked_trace(trace)
    profile = baseline(rows)
    groups = defaultdict(list)
    for r in rows:
        if r.get("elapsed", 0) >= 1.1:
            groups[r["phase"]].append(r)
    report = {}
    for name, group in groups.items():
        def values(key):
            return [r[key] for r in group if r.get(key) is not None]
        def mean(key):
            samples = values(key)
            return statistics.fmean(samples) if samples else None
        # +Inf 参与排序，不能只对有限值求分位数。
        p95 = percentile([math.inf if r["overflow"] else r["p95"] for r in group
                          if r["overflow"] or r.get("p95") is not None], 95)
        report[name] = dict(windows=len(group), usable=sum(valid(r) for r in group),
                            counts=markers[name]["counts"],
                            monitor_cpu_s=markers[name]["monitor_cpu_s"],
                            agent_cpu_s=markers[name]["agent_cpu_s"],
                            p95_lag_ms=percentile(values("lag_ms"), 95),
                            mean_qps=mean("qps"), mean_in_bps=mean("in_bps"),
                            mean_out_bps=mean("out_bps"), mean_error_ratio=mean("error_ratio"),
                            p95_of_p95_ms=None if p95 == math.inf else p95,
                            p95_overflow=p95 == math.inf,
                            overflow_windows=sum(r["overflow"] for r in group),
                            rss_change=values("rss")[-1]-values("rss")[0] if values("rss") else None,
                            min_available=min(values("available"), default=None))
    # 同一份输入仅改变确认窗口，并重新回放原方案验证可以回退。
    original = replay(rows, profile, 1)
    trial = replay(rows, profile, 3)
    longer = replay(rows, profile, 5)
    if replay(rows, profile, 1) != original:
        raise RuntimeError("回退验证失败")
    return dict(thresholds=profile, phases=report, one=evaluate(rows, original),
                three=evaluate(rows, trial), five=evaluate(rows, longer), rollback=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("input", type=Path)
    data = defaultdict(list)
    with parser.parse_args().input.open() as source:
        for line in source:
            item = json.loads(line)
            data[item["site"]].append(item)
    if set(data) != {"static", "proxy"}:
        parser.error("需要静态和代理两组完整实验")
    print(json.dumps({k: summarize(v) for k, v in data.items()}, indent=2, allow_nan=False))
