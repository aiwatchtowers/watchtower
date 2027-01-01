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
#   - what a push compares is the run's commit, not the branch's tip: a re-run
#     of an older commit must not take a later one's answer
#     (every paths-filter step of the workflow, codeindex-changes' too)
#   - codeindex-changes, the one filter outside the gate, is fail-open too: on
#     a push a failed filter runs the full grammars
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
    e=${e//steps.filter.outputs.codeindex/"'$FILTER'"}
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
done

# Every paths-filter step of the workflow, the gate's and any other: the same
# ref line and no base. On main the ref is empty: codeindex-changes filters a
# push there, and only a head named like the default branch is compared with
# the commit before the push; a commit id would be compared with main itself.
# On a pull request '' is no input.
WANT_REF="github.event_name == 'push' && github.ref != 'refs/heads/main' && github.sha || ''"
# refs <workflow-file>: prints what is wrong, nothing when all is right.
refs() {
    awk -v want="          ref: \${{ $WANT_REF }}" '
        function done_step() {
            if (!uses) return
            n++
            if (ref != want) print "step " n ": ref is not the pinned line: " (ref == "" ? "none" : ref)
            if (base) print "step " n ": sets base, a push must be compared with the default branch"
        }
        /^ *#/ { next }
        /^      - / || /^( |  |   |    )?[a-z]/ { done_step(); uses = 0; ref = ""; base = 0 }
        /uses: dorny\/paths-filter@/ { uses = 1 }
        /^          ref:/ { ref = $0 }
        /^          base:/ { base = 1 }
        END { done_step(); if (n < 3) print "found " n + 0 " paths-filter steps, want the 3 known ones at least" }' "$1"
}
wrong="$(refs "$CI")"
if [ -z "$wrong" ]; then
    echo "ok: every paths-filter step compares the pushed commit with the default branch"
else
    note_fail "a paths-filter step does not have \`ref: \${{ $WANT_REF }}\` (without it a push is compared by the branch's tip) or sets base:"
    printf '  %s\n' "$wrong"
fi
for on in "yes push $BRANCH" "no push $MAIN" "no pull_request $MERGE"; do
    read -r want EVENT REF <<< "$on"
    expect "the ref is the commit on $EVENT $REF" "$want" "${WANT_REF% && github.sha || \'\'}"
done

# codeindex-changes: its filter runs on main too, and a skipped or failed one
# means the full grammars. On a pull request a failure is the job's, as in the
# gate.
JOB="$(awk '/^  codeindex-changes:$/ { f = 1; next } f && /^  [a-z]/ { f = 0 } f && !/^ *#/' "$CI")"
filter="$(awk '/^      - / { on = ($0 == "      - id: filter") } on' <<< "$JOB")"
answer="$(field codeindex <<< "$JOB")"
for on in "no push $BRANCH false" "yes push $BRANCH true" "yes push $BRANCH" "no push $MAIN false" "yes push $MAIN" \
    "no pull_request $MERGE false" "yes pull_request $MERGE true" "yes workflow_dispatch $BRANCH"; do
    read -r want EVENT REF FILTER <<< "$on"
    expect "full grammars on $EVENT $REF, filter says '$FILTER'" "$want" "$answer"
done
for on in "yes push $BRANCH" "yes push $MAIN" "no pull_request $MERGE"; do
    read -r want EVENT REF <<< "$on"
    expect "codeindex-changes' filter may fail on $EVENT $REF" "$want" "$(field continue-on-error <<< "$filter")"
    expect "codeindex-changes' filter runs on $EVENT $REF" yes "$(field if <<< "$filter")"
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
if [ "$order" = "checkout check filter scope pick gotimings " ]; then
    echo "ok: the gate's steps are $order"
else
    note_fail "the gate's steps are '$order', want 'checkout check filter scope pick gotimings '"
fi

# The jobs that use the answers. An output that is right is worth nothing when
# the job asks something else of it, so each use is one exact line, and each
# output has one at least.
# consumers <workflow-file>: prints what is wrong, nothing when all is right.
# It reads the file once per output, so it needs a file, not /dev/stdin.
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
# The check can fail, and says exactly what is wrong: a copy of ci.yml with one
# defect gives that defect's lines and no other, an unchanged copy none.
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT
consumer_copy() { # consumer_copy <label> <sed script> <want: consumers' output, repeats dropped>
    local got
    sed "$2" "$CI" > "$WORK_DIR/copy.yml"
    got="$(consumers "$WORK_DIR/copy.yml" | sort -u)"
    if [ "$got" = "$3" ]; then echo "ok: $1"; else note_fail "$1: consumers said '$got', want '$3'"; fi
}
refs_copy() { # refs_copy <label> <awk script> <want: refs' output>
    local got
    awk "$2" "$CI" > "$WORK_DIR/copy.yml"
    got="$(refs "$WORK_DIR/copy.yml")"
    if [ "$got" = "$3" ]; then echo "ok: $1"; else note_fail "$1: refs said '$got', want '$3'"; fi
}
for n in 1 2 3; do
    refs_copy "paths-filter step $n without a ref is caught" "/^          ref:/ && ++n == $n { next } { print }" \
        "step $n: ref is not the pinned line: none"
done
refs_copy "a new paths-filter step without a ref is caught" \
    '{ print } END { print "  new:\n    steps:\n      - uses: dorny/paths-filter@v3\n        with:\n          filters: x" }' \
    "step 4: ref is not the pinned line: none"
refs_copy "a base is caught" "{ print } /^          ref:/ && ++n == 3 { print \"          base: main\" }" \
    "step 3: sets base, a push must be compared with the default branch"
RUNS="needs.gate.outputs.run == 'true'"
consumer_copy "an unchanged copy is right" "" ""
consumer_copy "a job that never runs is caught" "s/outputs\.mobile == 'true'/outputs.mobile != 'false' \&\& false/" \
    "    if: $RUNS && needs.gate.outputs.mobile != 'false' && false"
consumer_copy "a job that asks != 'false' is caught" "s/outputs\.deck == 'true'/outputs.deck != 'false'/" \
    "    if: $RUNS && needs.gate.outputs.deck != 'false'"
consumer_copy "a job without the dedupe is caught" "s/needs\.gate\.outputs\.run == 'true' && needs\.gate\.outputs\.go /needs.gate.outputs.go /" \
    "    if: needs.gate.outputs.go == 'true'"
consumer_copy "an answer no job uses is caught" "/^    if:.*outputs\.guide == /d" \
    "no job uses the gate's guide output"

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
