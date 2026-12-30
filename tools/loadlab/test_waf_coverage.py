import json
from pathlib import Path
import tempfile
import unittest

import waf_coverage as cov


class CoverageTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.sha = "a" * 40
        self.save("build.jsonl", [{"sha": self.sha, "dirty": ""}])
        self.rows = []
        for case in cov.ROUTES:
            for mode in cov.MODES:
                for proto in cov.PROTOS:
                    status = 405 if case in ("RW-03", "RW-04") else 403 if case in ("RW-06", "RW-07") and mode == "enforce" else 200
                    self.rows.append(dict(case=case, mode=mode, proto=proto, status=status, expect=status, passed=True,
                                          origin=[{}] if status == 200 else [], response="OK" if status == 200 else "",
                                          events=[dict(event_type="waf_block", blocked=True)] if status == 403 else []))

    def save(self, filename, rows):
        (self.root / filename).write_text("".join(json.dumps(row) + "\n" for row in rows), encoding="utf-8")

    def run_audit(self, component=False):
        self.save("results.jsonl", self.rows)
        return cov.audit(self.root, self.sha, self.root if component else None)

    def test_all_green_is_not_detector_effectiveness(self):
        result = self.run_audit()
        self.assertEqual(result["component_contracts"], 0)
        self.assertEqual(result["current_detector_effectiveness"], 0)
        self.assertEqual(result["unverified_detector_effectiveness"], 13)
        self.assertEqual(result["status_counts"], {200: 26, 405: 12, 403: 4})

    def test_old_sha(self):
        self.save("build.jsonl", [{"sha": "b" * 40, "dirty": ""}])
        with self.assertRaisesRegex(ValueError, "stale"):
            self.run_audit()

    def test_duplicate(self):
        self.rows.append(self.rows[0])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            self.run_audit()

    def test_missing(self):
        self.rows.pop()
        with self.assertRaisesRegex(ValueError, "missing network"):
            self.run_audit()

    def test_method_policy_not_waf(self):
        row = next(row for row in self.rows if row["status"] == 405)
        row["events"] = [dict(event_type="waf_block", blocked=True)]
        with self.assertRaisesRegex(ValueError, "method policy mislabeled"):
            self.run_audit()

    def test_component_suite_does_not_promote_network_claim(self):
        def event(test):
            return dict(Package="fast-https/modules/appfirewall", Test=test, Action="pass")
        suite = "TestDetectorEvidenceContract"
        events = [event(suite)] + [
            event(f"{suite}/{d}/{m}") for d in cov.DETECTORS for m in cov.MODES
        ]
        self.save("go-test.jsonl", events)
        self.assertEqual(self.run_audit(component=True)["component_contracts"], 13)
        self.assertEqual(self.run_audit(component=True)["current_detector_effectiveness"], 0)
        self.save("go-test.jsonl", events[:-1])
        with self.assertRaisesRegex(ValueError, "incomplete component"):
            self.run_audit(component=True)


if __name__ == "__main__":
    unittest.main()
