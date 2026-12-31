#!/bin/bash
# Checks which jobs the `gate` job of .github/workflows/ci.yml lets run, by
# event and by what the path filters answered: it takes the gate's own
# expressions out of ci.yml and evaluates them.
#
# Covers:
#   - a push to a branch other than main and a pull request are filtered: a
#     job is left out only when its filter said `false`
#   - the filters skipped, failed or without an answer (outputs '') → run
#   - push to main and workflow_dispatch → the filters are skipped, all run
#   - schedule → none run, the runner is still picked
#   - a failing filter step fails the gate on a pull request, not on a push
#   - a duplicate run (the dedupe says run=false) → no filter, no pick
#   - the checkout and the dedupe come before the filters, which compare with
#     the default branch (no `base` input) and fetch its history themselves
#   - the jobs ask `== 'true'` of these outputs, and each output has a job
# What the filters answer for a given diff is dorny/paths-filter's work, not
# checked here; test-ci-path-filters.sh checks their globs.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CI="$ROOT/.github/workflows/ci.yml"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

GATE="$(awk '/^  gate:$/ { f = 1; next } f && /^  [a-z]/ { f = 0 } f && !/^ *#/' "$CI")"
[ -n "$GATE" ] || { echo "FAIL: no gate job in ci.yml"; exit 1; }

# step <id>: the lines of one step of the gate (the checkout has no id).
step() {
    printf '%s\n' "$GATE" | awk -v want="$1" '
        /^      - / { on = (want == "checkout" ? /uses: actions\/checkout@/ : $0 == "      - id: " want) }
        on'
}
# field <name>: the first `<name>: …` value on stdin, without ${{ }}.
field() {
    awk -v key="$1:" '!seen && $1 == key { seen = 1; sub(/^ *[a-z-]+: /, ""); sub(/^\$\{\{ /, ""); sub(/ \}\}$/, ""); print }'
}

# holds <expression>: evaluates a GitHub expression of ==, !=, &&, || and
# parentheses over string literals and the contexts below. [[ ]] has the same
# operators and precedence; a context this does not know fails the test.
holds() {
    local e=$1
    e=${e//github.event_name/"'$EVENT'"}
    e=${e//github.ref/"'$REF'"}
    e=${e//steps.check.outputs.run/"'$RUN'"}
    e=${e//steps.filter.outputs.go/"'$FILTER'"}
    e=${e//steps.filter.outputs.mobile/"'$FILTER'"}
    e=${e//steps.filter.outputs.guide/"'$FILTER'"}
    e=${e//steps.filter.outputs.deck/"'$FILTER'"}
    e=${e//steps.scope.outputs.go_input/"'$SCOPE'"}
    e=${e//steps.scope.outputs.swift/"'$SCOPE'"}
    local rest
    rest=$(printf '%s' "$e" | sed "s/'[^']*'//g")
    if [ -z "$e" ] || [[ $rest =~ [^\ \(\)=!\&\|] ]]; then
        echo "cannot evaluate: '$1'" >&2
        return 2
    fi
    eval "[[ $e ]]"
}

# expect <label> <yes|no> <expression>, in the current
# EVENT/REF/RUN/FILTER/SCOPE.
RUN=true
expect() {
    local rc=0 got
    holds "$3" || rc=$?
    case "$rc" in 0) got=yes ;; 1) got=no ;; *) got=error ;; esac
    if [ "$got" = "$2" ]; then echo "ok: $1: $2"; else note_fail "$1: got $got, want $2 ($3)"; fi
}
output() { printf '%s\n' "$GATE" | field "$1"; }

# jobs <label> <event> <ref> <filter answer> <scope answer> <go> <swift>
#   <mobile, guide and deck> <pick step>
jobs() {
    EVENT=$2 REF=$3 FILTER=$4 SCOPE=$5
    local name
    expect "$1: go" "$6" "$(output go)"
    expect "$1: swift" "$7" "$(output swift)"
    for name in mobile guide deck; do expect "$1: $name" "$8" "$(output "$name")"; done
    expect "$1: pick step" "$9" "$(step pick | field if)"
}
MAIN=refs/heads/main
BRANCH=refs/heads/feature/x
MERGE=refs/pull/7/merge
for on in "push $BRANCH" "pull_request $MERGE"; do
    event=${on% *} ref=${on#* }
    jobs "$event, no filter matches" "$event" "$ref" false false no no no no
    jobs "$event, only filter matches" "$event" "$ref" true false yes no yes no
    jobs "$event, only scope matches" "$event" "$ref" false true yes yes no yes
done
jobs "push, both filters failed" push "$BRANCH" "" "" yes yes yes yes
jobs "push, filter failed" push "$BRANCH" "" false yes no yes no
jobs "push, scope failed" push "$BRANCH" false "" yes yes no yes
jobs "push to main" push "$MAIN" "" "" yes yes yes yes
jobs "workflow_dispatch" workflow_dispatch "$BRANCH" "" "" yes yes yes yes
jobs "schedule" schedule "$MAIN" "" "" no no no yes
# A duplicate: the skipped filters leave the outputs at "run", and every job
# asks for run == 'true' first (checked below).
RUN=false
jobs "duplicate push" push "$BRANCH" "" "" yes yes yes no
# The dedupe without an answer filters nothing out.
RUN=""
jobs "push, no dedupe answer" push "$BRANCH" "" "" yes yes yes yes
RUN=true

# The steps themselves.
for id in filter scope; do
    body="$(step "$id")"
    for on in "yes push $BRANCH" "yes pull_request $MERGE" "no push $MAIN" "no workflow_dispatch $BRANCH" "no schedule $MAIN"; do
        read -r want EVENT REF <<< "$on"
        expect "$id step runs on $EVENT $REF" "$want" "$(field if <<< "$body")"
        RUN=false
        expect "$id step runs on a duplicate $EVENT $REF" no "$(field if <<< "$body")"
        RUN=true
    done
    EVENT=push REF=$BRANCH
    expect "$id step may fail on a push" yes "$(field continue-on-error <<< "$body")"
    EVENT=pull_request REF=$MERGE
    expect "$id step may fail on a pull request" no "$(field continue-on-error <<< "$body")"
    if grep -qE '^ +(base|ref):' <<< "$body"; then
        note_fail "$id step sets base or ref: a push must be compared with main's merge base"
    else
        echo "ok: $id step compares with the default branch"
    fi
done

# A shallow checkout (no fetch-depth: one commit), then the dedupe, then the
# filters. They fetch the history they compare with themselves, inside the
# step a push lets fail; the checkout's own failure would fail the gate.
depth="$(step checkout | field fetch-depth)"
if [ -z "$depth" ]; then
    echo "ok: the gate's checkout is one commit deep"
else
    note_fail "the gate's checkout has fetch-depth '$depth': the filters fetch the history themselves"
fi
order="$(printf '%s\n' "$GATE" | awk '/^      - uses: actions\/checkout@/ { print "checkout" } /^      - id: / { print $3 }' | tr '\n' ' ')"
if [ "$order" = "checkout check filter scope pick " ]; then
    echo "ok: the gate's steps are $order"
else
    note_fail "the gate's steps are '$order', want 'checkout check filter scope pick '"
fi

# The jobs that use the answers. An output that is right is worth nothing when
# the job asks something else of it, so each use is one exact line, and each
# output has one at least.
# consumers <workflow-file>: prints what is wrong, nothing when all is right.
consumers() {
    local name uses
    for name in go swift mobile guide deck; do
        uses="$(grep -vE '^ *#' "$1" | grep -E "needs\.gate\.outputs(\.$name([^a-z_-]|\$)|\[)" || true)"
        if [ -z "$uses" ]; then echo "no job uses the gate's $name output"; continue; fi
        grep -vxF "    if: needs.gate.outputs.run == 'true' && needs.gate.outputs.$name == 'true'" <<< "$uses" || true
    done
}
wrong="$(consumers "$CI")"
if [ -z "$wrong" ]; then
    echo "ok: every job that uses a filter's answer asks for run == 'true' && <answer> == 'true'"
else
    note_fail "a job's if: is not \`needs.gate.outputs.run == 'true' && needs.gate.outputs.<answer> == 'true'\`:"
    printf '%s\n' "$wrong"
fi
# The check can fail.
consumer_mutant() { # consumer_mutant <label> <sed script>
    local changed
    changed="$(sed "$2" "$CI")"
    if [ "$changed" = "$(cat "$CI")" ]; then note_fail "$1: the mutation changed nothing"; return; fi
    if [ -n "$(consumers /dev/stdin <<< "$changed")" ]; then echo "ok: $1 is caught"; else note_fail "$1 went unnoticed"; fi
}
consumer_mutant "a job that never runs" "s/outputs\.mobile == 'true'/outputs.mobile != 'false' \&\& false/"
consumer_mutant "a job that asks != 'false'" "s/outputs\.deck == 'true'/outputs.deck != 'false'/"
consumer_mutant "a job without the dedupe" "s/needs\.gate\.outputs\.run == 'true' && needs\.gate\.outputs\.go /needs.gate.outputs.go /"
consumer_mutant "an answer no job uses" "/^    if:.*outputs\.guide == /d"

# The evaluation can fail: an output that asks for `true` skips the job when
# its filter failed, and one that asks for the event does not filter a push.
EVENT=push REF=$BRANCH FILTER="" SCOPE=""
expect "caught: == 'true' with a failed filter" no "github.event_name != 'schedule' && steps.filter.outputs.mobile == 'true'"
FILTER=false
expect "caught: not filtered on a push" yes "github.event_name != 'schedule' && (github.event_name != 'pull_request' || steps.filter.outputs.mobile == 'true')"

if [ "$FAILURES" -gt 0 ]; then
    echo "test-ci-gate-push-filter: $FAILURES failure(s)"
    exit 1
fi
echo "test-ci-gate-push-filter: all ok"
