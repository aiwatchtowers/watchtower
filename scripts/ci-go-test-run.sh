#!/bin/bash
# Usage: scripts/ci-go-test-run.sh '<run-regex>' <package>...
#
# Runs `go test -v -run <run-regex> <package>...` and also fails when the
# regex selected less than it names. Plain `go test -run` passes when a
# package has no matching test, or when one alternative of `A|B|C` matches
# nothing (a renamed test), or when the parent of `Top/sub` runs but the
# subtest is gone, so a CI step could keep passing while testing nothing.
# Here every package must have test files and run a test, and every alternative must have a
# test (or, for `Top/sub`, a subtest) that PASSED: a skipped one counts as
# not run, since a skip on one OS is what such a step is there to catch.
#
# The regex follows go test's levels: split on `/` (at most two levels),
# each level an alternation split on `|`. Groups are refused (the split
# would read them wrongly), and so are backslash escapes: the check matches
# with awk ERE, which reads them differently from Go's RE2.
# Tested by scripts/tests/test-ci-go-test-run.sh.
set -uo pipefail

if [ $# -lt 2 ]; then
    echo "usage: $0 '<run-regex>' <package>..." >&2
    exit 2
fi
re="$1"
shift
case "$re" in
    *'('* | *')'*) echo "ci-go-test-run: no groups in the regex, got: $re" >&2; exit 2 ;;
    *\\*) echo "ci-go-test-run: no backslash escapes in the regex (awk ERE is not RE2), got: $re" >&2; exit 2 ;;
    */*/*) echo "ci-go-test-run: at most two levels (Top/sub), got: $re" >&2; exit 2 ;;
esac

log="$(mktemp)"
trap 'rm -f "$log"' EXIT

go test -v -run "$re" "$@" 2>&1 | tee "$log"
rc=${PIPESTATUS[0]}
if [ "$rc" -ne 0 ]; then
    exit "$rc"
fi

fail=0
if grep -qF '[no test files]' "$log"; then
    echo "::error::ci-go-test-run: a listed package has no test files for -run '$re':"
    grep -F '[no test files]' "$log" || true
    fail=1
fi
if grep -q 'no tests to run' "$log"; then
    echo "::error::ci-go-test-run: a package ran no test for -run '$re':"
    grep 'no tests to run' "$log" | grep -v '^testing: warning' || true
    fail=1
fi

# The tests that passed, one name per line (subtests as Top/sub).
passed="$(sed -nE 's/^ *--- PASS: ([^ ]+) .*/\1/p' "$log" | sort -u)"

top="${re%%/*}"
sub=""
[ "$top" != "$re" ] && sub="${re#*/}"

IFS='|' read -ra top_alts <<< "$top"
for alt in "${top_alts[@]}"; do
    if [ -z "$sub" ]; then
        hit="$(printf '%s\n' "$passed" | awk -F/ -v a="$alt" 'NF == 1 && $1 ~ a { print; exit }')"
    else
        hit="$(printf '%s\n' "$passed" | awk -F/ -v a="$alt" -v s="$sub" 'NF >= 2 && $1 ~ a && $2 ~ s { print; exit }')"
    fi
    [ -n "$hit" ] || { echo "::error::ci-go-test-run: '$alt' (of -run '$re') passed no test"; fail=1; }
done
if [ -n "$sub" ]; then
    IFS='|' read -ra sub_alts <<< "$sub"
    for alt in "${sub_alts[@]}"; do
        hit="$(printf '%s\n' "$passed" | awk -F/ -v t="$top" -v a="$alt" 'NF >= 2 && $1 ~ t && $2 ~ a { print; exit }')"
        [ -n "$hit" ] || { echo "::error::ci-go-test-run: subtest '$alt' (of -run '$re') passed under no test"; fail=1; }
    done
fi

exit "$fail"
