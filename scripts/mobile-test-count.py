#!/usr/bin/env python3
"""Fails when the newest phone test run ran fewer tests than FLOOR.

Usage: scripts/mobile-test-count.py [<folder of .xcresult bundles>]

The phone tests can run on several simulator clones (Makefile, MOBILE_TEST_WORKERS).
A clone that dies hands its classes to the others; should xcodebuild ever drop
them instead and still end green, only the number of tests shows it. A run
with no readable bundle fails too: nobody knows then what it ran.
"""
import json
import pathlib
import subprocess
import sys

# How many tests a whole run has at least, skipped ones counted: 3836 on
# 2026-12-31, less a margin smaller than any one clone's share. Adding tests
# needs no edit. Lower it only in the change that deletes that many tests; raise
# it now and then to about 50 under the total this script prints.
FLOOR = 3780

BUNDLES = "WatchtowerMobile/DerivedData/Logs/Test"


def total(bundle):
    done = subprocess.run(
        ["xcrun", "xcresulttool", "get", "test-results", "summary", "--path", str(bundle), "--compact"],
        capture_output=True, text=True,
    )
    if done.returncode != 0:
        raise ValueError(f"xcresulttool exited {done.returncode}: {' '.join(done.stderr.split())[:300]}")
    count = json.loads(done.stdout).get("totalTestCount")
    if type(count) is not int:
        raise ValueError("its summary has no totalTestCount")
    return count


def main():
    folder = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else BUNDLES)
    # The name holds the time the run started, so the newest run sorts last.
    bundles = sorted(folder.glob("*.xcresult"))
    if not bundles:
        return f"no result bundle in {folder}: the number of tests that ran is unknown"
    newest = bundles[-1]
    try:
        count = total(newest)
    except (ValueError, AttributeError, OSError) as error:
        return f"cannot read {newest.name}: {error}"
    if count < FLOOR:
        return f"only {count} tests in {newest.name}, at least {FLOOR} expected: some were never run (FLOOR in {sys.argv[0]})"
    print(f"{count} tests in {newest.name}, at least {FLOOR} expected")
    return 0


if __name__ == "__main__":
    sys.exit(main())
