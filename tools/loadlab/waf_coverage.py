"""Offline layer audit for already-saved loadlab rewrite results.

This reader does not send requests, replay attack corpora, or infer detector
effectiveness. It consumes build.jsonl + results.jsonl from rewrite_check.py
and optionally go test -json output from TestDetectorEvidenceContract.
"""
import argparse
from collections import Counter
import json
from pathlib import Path
import re

DETECTORS = (
    "sqli", "nosqli", "xss", "cmdi", "ssti", "ldapi", "lfi", "xxe", "ssrf",
    "openredirect", "smuggling", "crlf", "graphql",
)
MODES = ("disabled", "monitor", "enforce")
PROTOS = ("1.1", "2")
# The direct and rewritten strict-route cases reach the method policy first.
# RW-05 is the document compatibility control; RW-06/07 are inert HTML.
ROUTES = {
    "RW-01": ("sqli",), "RW-02": ("sqli",), "RW-03": (), "RW-04": (),
    "RW-05": ("xss", "cmdi"), "RW-06": ("xss", "cmdi"), "RW-07": ("xss", "cmdi"),
}


def lines(path):
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines()]


def audit(root, sha, component_root=None):
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise ValueError("expected a complete commit SHA")
    meta, = lines(root / "build.jsonl")
    if meta.get("sha") != sha or meta.get("dirty") != "":
        raise ValueError("network build is stale or not a clean checkout")

    combinations = {(case, mode, proto) for case in ROUTES for mode in MODES for proto in PROTOS}
    counts = Counter()
    observed = {d: set() for d in DETECTORS}
    for row in lines(root / "results.jsonl"):
        case, mode, proto = key = (row["case"], row["mode"], row["proto"])
        if key not in combinations:
            raise ValueError(f"unexpected or duplicate network case: {key}")
        combinations.remove(key)
        status = 405 if case in ("RW-03", "RW-04") else 403 if case in ("RW-06", "RW-07") and mode == "enforce" else 200
        events = row["events"]
        if (row["passed"] is not True or row["status"] != status or row["expect"] != status
                or len(row["origin"]) != int(status == 200)):
            raise ValueError(f"response/origin/expectation mismatch: {key}")
        if status == 405 and events:
            raise ValueError(f"method policy mislabeled as WAF: {key}")
        if status == 403 and (
            len(events) != 1 or events[0].get("event_type") != "waf_block" or events[0].get("blocked") is not True
        ):
            raise ValueError(f"inert control without corresponding WAF verdict: {key}")
        if status == 200 and (row["response"] != "OK" or any(event.get("blocked") is True for event in events)):
            raise ValueError(f"allowed control with contradictory evidence: {key}")
        counts[status] += 1
        for d in ROUTES[case]:
            if mode != "disabled":
                observed[d].add(case)
    if combinations:
        raise ValueError(f"missing network cases: {sorted(combinations)}")

    verified = set()
    if component_root is not None:
        meta, = lines(component_root / "build.jsonl")
        if meta.get("sha") != sha or meta.get("dirty") != "":
            raise ValueError("component build is stale or not a clean checkout")
        seen = set()
        suite = "TestDetectorEvidenceContract"
        complete = False
        for event in lines(component_root / "go-test.jsonl"):
            if event.get("Package") != "fast-https/modules/appfirewall":
                continue
            case = event.get("Test", "")
            action = event.get("Action")
            if action == "fail":
                raise ValueError(f"failed component suite: {case or 'package'}")
            if case == suite and action == "pass":
                complete = True
            if not case.startswith(suite + "/") or action != "pass":
                continue
            parts = case.split("/")
            if len(parts) == 3:
                key = tuple(parts[1:])
                if key in seen or key[0] not in DETECTORS or key[1] not in MODES:
                    raise ValueError(f"unexpected or duplicate component case: {case}")
                seen.add(key)
        expected = {(d, m) for d in DETECTORS for m in MODES}
        if not complete or seen != expected:
            raise ValueError(f"incomplete component suite: {sorted(expected - seen)}")
        verified = {d for d, _ in seen}

    return {
        "commit": sha,
        "registered": len(DETECTORS),
        "component_contracts": len(verified),
        "network_control_rows": sum(counts.values()),
        "status_counts": dict(counts),
        "current_detector_effectiveness": 0,
        "unverified_detector_effectiveness": len(DETECTORS),
        "detectors": [
            {"name": d, "component": "benign_configuration_contract" if d in verified else "not_observed",
             "related_control_cases": sorted(observed[d]), "detection_effectiveness": "NOT TESTED",
             "reason": "this evidence scope contains no positive detector effectiveness assertion"}
            for d in DETECTORS
        ],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("network", type=Path)
    parser.add_argument("sha")
    parser.add_argument("--component", type=Path)
    args = parser.parse_args()
    try:
        result = audit(args.network, args.sha, args.component)
    except (ValueError, TypeError, KeyError, OSError) as error:
        parser.exit(1, f"invalid evidence: {error}\n")
    print(json.dumps(result, indent=2, ensure_ascii=False))


if __name__ == "__main__":
    main()
