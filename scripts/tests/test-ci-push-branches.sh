#!/bin/bash
# Checks which branches a push starts CI for (.github/workflows/ci.yml,
# on.push.branches): main and feature/* do, a plan task's branch does not:
# feature/<name>-tNN, then an optional lower-case letter, then an optional
# -<suffix>. A pull request is not filtered, so one from a task branch still
# runs.
#
# GitHub evaluates the patterns, so this re-implements the subset ci.yml uses,
# from "Filter pattern cheat sheet" in GitHub's workflow syntax reference:
# `*` is any run of characters but `/`, `[0-9]` and `[a-z]` one character, `+`
# one or more of the preceding one; the patterns apply in order and the last match wins,
# `!` meaning "exclude". A pattern outside the subset fails the test.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CI="$ROOT/.github/workflows/ci.yml"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

# push_patterns <workflow-file>: on.push.branches (a one-line list), one
# pattern a line, unquoted.
push_patterns() {
    awk '
        /^[a-z]/ { on = ($0 == "on:") }
        on && /^  [a-z_]+:/ { push = ($1 == "push:") }
        on && push && /^    branches: \[.*\]$/ { sub(/^    branches: \[/, ""); sub(/\]$/, ""); print }
    ' "$1" | tr ',' '\n' | sed -e 's/^ *//' -e 's/ *$//' -e "s/^'\(.*\)'\$/\1/"
}

# runs <patterns> <branch>: a push to the branch starts CI.
runs() {
    local pattern want on=1 re
    while IFS= read -r pattern; do
        want=0
        case "$pattern" in '!'*) want=1 pattern=${pattern#!} ;; esac
        re="^${pattern//\*/[^/]*}\$"
        if [[ $2 =~ $re ]]; then on=$want; fi
    done <<< "$1"
    return "$on"
}

PATTERNS="$(push_patterns "$CI")"
if [ -z "$PATTERNS" ]; then
    echo "FAIL: no one-line on.push.branches list in ci.yml"
    exit 1
fi
SUBSET='^!?([A-Za-z0-9/_-]|\*|\[(0-9|a-z)\]\+?)+$'
while IFS= read -r p; do
    [[ $p =~ $SUBSET ]] && [[ $p != *'**'* ]] || note_fail "pattern '$p' is outside the subset this test translates — extend it"
done <<< "$PATTERNS"

expect() { # expect <yes|no> <branch>
    local got=no
    if runs "$PATTERNS" "$2"; then got=yes; fi
    if [ "$got" = "$1" ]; then echo "ok: push to $2 starts CI: $1"; else note_fail "push to $2 starts CI: got $got, want $1"; fi
}
expect yes main
expect yes feature/x
expect yes feature/x-tools
expect yes feature/x-t
expect yes feature/t1-x
expect yes feature/t1
expect no feature/x-t1
expect no feature/x-t01
expect no feature/x-t12
expect no feature/123-some-name-t07
expect no feature/x-t4a
expect no feature/x-t3-engine
expect no feature/1170-t18-hangfix
expect no feature/x-t7b-resolvers
# One letter only: more of them after the number make another word.
expect yes feature/x-t1abc
expect yes feature/x-t1abc-y
expect yes feature/x-t-1
expect yes feature/x-test1-y
expect no fix/x

# The check can fail: without the exclusion, or with it before the positive
# pattern that would override it, a task branch runs.
task_branch_runs() { # task_branch_runs <label> <patterns> [branch]
    if runs "$2" "${3:-feature/x-t01}"; then echo "ok: $1 is caught"; else note_fail "$1 went unnoticed"; fi
}
task_branch_runs "a missing exclusion" "$(grep -v '^!' <<< "$PATTERNS")"
task_branch_runs "an exclusion put first" "$(grep '^!' <<< "$PATTERNS"; grep -v '^!' <<< "$PATTERNS")"
# Each exclusion is needed: the branch only it covers runs without it.
without() { grep -vxF -e "$1" <<< "$PATTERNS"; }
task_branch_runs "a missing -tNN" "$(without '!feature/*-t[0-9]+')"
task_branch_runs "a missing -tNNa" "$(without '!feature/*-t[0-9]+[a-z]')" feature/x-t4a
task_branch_runs "a missing -tNN-<suffix>" "$(without '!feature/*-t[0-9]+-*')" feature/x-t3-engine
task_branch_runs "a missing -tNNa-<suffix>" "$(without '!feature/*-t[0-9]+[a-z]-*')" feature/x-t7b-resolvers

# A pull request runs whatever its branch is called: the trigger has no
# filter of its own.
if awk '
    /^  pull_request:$/ { found = 1; inside = 1; next }
    /^( ? ?[^ #]|$)/ { inside = 0 }
    inside && !/^ *#/ { bad = 1 }
    END { exit !(found && !bad) }
' "$CI"; then
    echo "ok: pull_request has no filter"
else
    note_fail "ci.yml's pull_request trigger is gone or filtered: a task branch's PR must run CI"
fi

if [ "$FAILURES" -gt 0 ]; then
    echo "test-ci-push-branches: $FAILURES failure(s)"
    exit 1
fi
echo "test-ci-push-branches: all ok"
