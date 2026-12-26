# Sourced by the test and lint scripts: keeps a local run from taking the whole
# machine (#3432). coverage-gate.sh starts ten `go test` processes, and each
# would otherwise use every core. Four threads per Go process, and a priority
# below the apps in front. A caller's GOMAXPROCS wins. CI sets its own limits
# (ci.yml), so nothing changes there. The Makefile's LOW_PRIO and GOMAXPROCS
# do the same for the recipes that call go or swift directly.
if [ -z "${CI:-}" ]; then
    export GOMAXPROCS="${GOMAXPROCS:-4}"
    # An absolute value, so a script started by a niced make keeps the same
    # one; it fails when the caller is already lower, which is fine.
    renice 10 -p $$ > /dev/null 2>&1 || true
fi
