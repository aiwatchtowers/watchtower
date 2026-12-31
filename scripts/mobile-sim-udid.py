#!/usr/bin/env python3
"""Prints the UDID of the simulator an xcodebuild destination names.

Usage: scripts/mobile-sim-udid.py '<destination>'

`simctl` finds a device by name on any runtime, xcodebuild by name and OS, so a
warm-up by name can start a device the tests do not run on (Makefile,
mobile-build-for-testing and mobile-test-without-building).

Prints nothing for a destination that names no simulator (generic, or a real
device). Exits 1 when it names one that does not exist.
"""
import json
import re
import subprocess
import sys


def xcrun(*args):
    return subprocess.check_output(("xcrun",) + args, text=True)


def version(text):
    return tuple(int(part) for part in text.split("."))


def main(destination):
    keys = dict(part.split("=", 1) for part in destination.split(",") if "=" in part)
    if keys.get("platform") != "iOS Simulator" or not ("id" in keys or "name" in keys):
        return 0

    devices = []  # (runtime version, udid, name)
    listed = json.loads(xcrun("simctl", "list", "devices", "available", "-j"))["devices"]
    for runtime, entries in listed.items():
        found = re.search(r"\.iOS-(\d+)-(\d+)", runtime)
        if found:
            ios = (int(found[1]), int(found[2]))
            devices += [(ios, d["udid"], d["name"]) for d in entries if d.get("isAvailable", True)]

    if "id" in keys:
        matches = [d for d in devices if d[1] == keys["id"]]
    else:
        matches = [d for d in devices if d[2] == keys["name"]]
        wanted = keys.get("OS", "latest")
        if wanted != "latest":
            matches = [d for d in matches if d[0] == version(wanted)[:2]]
        else:
            # OS:latest is "the most recent version of iOS supported by this
            # version of Xcode" (man xcodebuild): the newest runtime no newer
            # than its SDK. A newer one comes last rather than being refused,
            # and a name only an older runtime has is left to xcodebuild,
            # which stops before it compiles.
            sdk = version(xcrun("--sdk", "iphonesimulator", "--show-sdk-version").strip())[:2]
            matches.sort(key=lambda d: (d[0] <= sdk, d[0]), reverse=True)

    if not matches:
        print(f"mobile-sim-udid: no available iOS simulator matches '{destination}' "
              "(xcrun simctl list devices available)", file=sys.stderr)
        return 1
    if len(matches) > 1 and matches[0][0] == matches[1][0]:
        print(f"mobile-sim-udid: several simulators match '{destination}', warming {matches[0][1]}; "
              "name one with id= to be sure of it", file=sys.stderr)
    print(matches[0][1])
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1]))
