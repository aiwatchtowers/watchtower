#!/usr/bin/env python3
"""Prints the UDID of the simulator an xcodebuild destination names.

Usage: scripts/mobile-sim-udid.py '<destination>'

CI's two phone test steps warm a simulator with `simctl` and then hand the same
UDID to xcodebuild as `id=`, so both use one device (Makefile,
mobile-build-for-testing and mobile-test-without-building).

Prints nothing for a destination that names no simulator (generic, or a real
device). Exits 1 when it names one that does not exist. It is never stricter
than xcodebuild about what it accepts.
"""
import json
import re
import subprocess
import sys


def xcrun(*args):
    done = subprocess.run(("xcrun",) + args, capture_output=True, text=True)
    if done.returncode != 0:
        said = " ".join(done.stderr.split())
        raise RuntimeError(f"xcrun {' '.join(args)} exited {done.returncode}: {said}")
    return done.stdout


def simulators():
    """(iOS version, UDID, name) of every available iOS simulator."""
    listed = json.loads(xcrun("simctl", "list", "devices", "available", "-j"))["devices"]
    devices = []
    for runtime, entries in listed.items():
        found = re.search(r"\.iOS-(\d+)-(\d+)(?:-(\d+))?", runtime)
        if found:
            ios = tuple(int(part) for part in found.groups() if part is not None)
            devices += [(ios, d["udid"], d["name"]) for d in entries if d.get("isAvailable", True)]
    return devices


def matching(keys):
    """The simulators the destination's id=, or name= and OS=, can mean, best first."""
    if "id" in keys:
        return [d for d in simulators() if d[1] == keys["id"]]
    matches = [d for d in simulators() if d[2] == keys["name"]]
    wanted = keys.get("OS", "latest")
    if wanted == "latest":
        # OS:latest is "the most recent version of iOS supported by this version
        # of Xcode" (man xcodebuild): the newest runtime no newer than its SDK,
        # a newer one only when there is no other.
        sdk = xcrun("--sdk", "iphonesimulator", "--show-sdk-version").strip()
        sdk = tuple(int(part) for part in sdk.split("."))[:2]
        return sorted(matches, key=lambda d: (d[0][:2] <= sdk, d[0]), reverse=True)
    if not re.fullmatch(r"\d+(\.\d+)*", wanted):
        return []
    # By the leading numbers both sides have: 27 is any 27.x, 27.2 covers
    # 27.2.1, and 26.4.1 finds the runtime listed as 26.4.
    wanted = tuple(int(part) for part in wanted.split("."))
    matches = [d for d in matches if all(a == b for a, b in zip(d[0], wanted))]
    return sorted(matches, key=lambda d: d[0], reverse=True)


def main(destination):
    pairs = (part.split("=", 1) for part in destination.split(",") if "=" in part)
    keys = {key.strip(): value.strip() for key, value in pairs}
    platform = keys.get("platform")
    if platform == "iOS Simulator":
        if "id" not in keys and "name" not in keys:
            return 0
    elif platform is not None or "id" not in keys:
        return 0

    matches = matching(keys)
    if matches:
        print(matches[0][1])
    elif platform is not None:
        raise RuntimeError("no available iOS simulator matches it (xcrun simctl list devices available)")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1]))
    except Exception as error:  # make's log gets one line, not a traceback
        print(f"mobile-sim-udid: '{sys.argv[1]}': {error}", file=sys.stderr)
        sys.exit(1)
