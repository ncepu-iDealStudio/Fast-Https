import unittest
import json
import tempfile
from pathlib import Path

from analyze import baseline, replay, summarize
from run import window, phases, prepare


def sample(t, phase="steady", **changes):
    row = dict(site="proxy", instance="a", second=t, phase=phase,
               qps=60, out_bps=60000, in_bps=6000, responses=60, samples=60,
               p50=1, p95=5, p99=10, error_ratio=0, rss=20000000,
               available=900000000, overflow=False)
    return row | changes


def pressure(t, **changes):
    fields = dict(qps=120, error_ratio=.1, p95=50)
    return sample(t, "fault", **(fields | changes))


class TestReplay(unittest.TestCase):
    def test_reject_partial_and_wrong_status(self):
        with self.assertRaises(ValueError):
            summarize(self.steady)
        from run import validate_counts
        validate_counts("proxy", "fault", {200: 1152, 503: 288})
        with self.assertRaises(ValueError):
            validate_counts("proxy", "fault", {200: 1440})
        with self.assertRaises(ValueError):
            validate_counts("static", "step1", {200: 239, 404: 1})

    def test_isolated_config(self):
        with tempfile.TemporaryDirectory() as tmp:
            bundle = Path(tmp)
            (bundle/"fast-https.json").write_text('{"http":{"include":["/other"]}}')
            (bundle/"mime.json").write_text("{}")
            root = bundle/"server"
            prepare(root, bundle, "static", 1)
            config = json.loads((root/"config/fast-https.json").read_text())
            self.assertEqual(config["http"]["include"], ["./conf.d"])

    def test_complete_run_and_overflow(self):
        trace = []
        for name, seconds, rate in phases("proxy"):
            total = seconds * rate
            errors = total // 5 if name in ("burst", "fault") else 0
            counts = {"200": total-errors} if total else {}
            if errors:
                counts["503"] = errors
            for i in range(seconds):
                overflow = name == "fault" and i >= seconds - 2
                trace.append(sample(len(trace), name, elapsed=i+.5, qps=rate,
                                    p95=None if overflow else 1, overflow=overflow,
                                    error_ratio=.2 if errors else 0))
            trace.append(dict(site="proxy", phase=name, done=True, counts=counts,
                              monitor_cpu_s=.01, agent_cpu_s=.02))
        result = summarize(trace)
        fault = result["phases"]["fault"]
        self.assertIsNone(fault["p95_of_p95_ms"])
        self.assertTrue(fault["p95_overflow"])
        self.assertEqual(result["three"]["false_positives"], 1)
        self.assertEqual(result["five"]["false_positives"], 0)
        self.assertEqual(result["five"]["missed"], 0)
        self.assertTrue(result["rollback"])
        for broken in (trace[:-1], trace[:-10], trace[6:], trace + trace,
                       [trace[0] | {"instance": "other"}] + trace[1:]):
            with self.assertRaises(ValueError):
                summarize(broken)

    def setUp(self):
        self.steady = [sample(t) for t in range(40)]
        self.profile = baseline(self.steady)

    def test_isolated_healthy_baseline(self):
        self.assertEqual(self.profile["qps"], 90)
        self.assertEqual(self.profile["out_bps"], 90000)
        self.assertEqual(self.profile["p95_ms"], 10)
        self.assertEqual(self.profile["rss_growth"], 8 * 1024 * 1024)
        self.assertEqual(baseline(self.steady + [pressure(41)]), self.profile)
        for rows in (self.steady[:29], self.steady + [sample(40, site="other")],
                     [sample(t, error_ratio=.15) for t in range(40)],
                     [sample(t, samples=3) for t in range(40)],
                     [sample(t, qps=0, in_bps=0, out_bps=0) for t in range(40)],
                     [sample(t, instance=str(t)) for t in range(40)]):
            with self.assertRaises(ValueError):
                baseline(rows)

    def test_one_signal_never_triggers(self):
        for change in (dict(qps=300), dict(error_ratio=1), dict(p95=50),
                       dict(out_bps=999999), dict(rss=99999999, available=3000000)):
            self.assertEqual(replay([sample(i, **change) for i in range(6)], self.profile), [])

    def test_confirmation_recovery_cooldown(self):
        stream = [pressure(i) for i in range(5)] + [sample(5), sample(6)]
        stream += [pressure(i) for i in range(7, 11)]
        stream += [sample(i) for i in range(11, 16)] + [pressure(i) for i in range(16, 19)]
        self.assertEqual(replay(stream, self.profile), [("observe", 2), ("recovered", 6), ("observe", 18)])
        self.assertEqual(replay(stream[:2], self.profile, sustain=1), [("observe", 0)])
        self.assertEqual(replay(stream[:2], self.profile), [])

    def test_bad_windows_interrupt_streak(self):
        for middle in [pressure(1, instance="b"), pressure(1, responses=1),
                       pressure(1, samples=19), pressure(1, p95=None), pressure(1, error_ratio=None),
                       pressure(1, out_bps=None), pressure(1, qps=None), pressure(0), pressure(4)]:
            self.assertEqual(replay([pressure(0), middle, pressure(2)], self.profile), [])
        self.assertEqual(replay([pressure(i, p95=None, overflow=True, error_ratio=0)
                                 for i in range(3)], self.profile), [("observe", 2)])

    def test_memory_requires_resource_and_service_evidence(self):
        rows = [sample(t, p95=50, rss=20000000+t*5000000, available=900000000-t*5000000)
                for t in range(6)]
        self.assertTrue(replay(rows, self.profile))
        for key in ("rss", "available"):
            self.assertFalse(replay([row | {key: None} for row in rows], self.profile))

    def test_real_window_shape_and_boundaries(self):
        self.assertEqual({name for name, _, _ in phases("proxy")} >=
                         {"idle", "step1", "step2", "burst", "steady", "fault", "recover"}, True)
        data = {"collection":"ok","process":{"state":"alive","identity":"4:11","memory_bytes":42},
                "rates":{"qps":80,"completed_responses":79,"window_seconds":1,
                         "latency":{"samples":78,"p50_le_ms":1,"p95_le_ms":5,"max_finite_ms":5000},
                         "in_bytes_per_second":10,"out_bytes_per_second":20,"http_5xx_ratio":0}}
        row = window(data)
        self.assertEqual((row["samples"], row["responses"], row["p95"], row["p99"]), (78,79,5,None))
        self.assertFalse(row["overflow"])
        self.assertIsNone(window(data | {"collection":"unreachable"})["qps"])
        self.assertIsNone(window(data | {"process":{"state":"unknown"}})["rss"])
        self.assertIsNone(window(data | {"rates":{}})["error_ratio"])


if __name__ == "__main__":
    unittest.main()
