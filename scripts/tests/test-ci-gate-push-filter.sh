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
#   - a pushed branch has the whole history, checked out before the filters,
#     which compare with the default branch (no `base` input)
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

# expect <label> <yes|no> <expression>, in the current EVENT/REF/FILTER/SCOPE.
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

# The steps themselves.
for id in filter scope; do
    body="$(step "$id")"
    for on in "yes push $BRANCH" "yes pull_request $MERGE" "no push $MAIN" "no workflow_dispatch $BRANCH" "no schedule $MAIN"; do
        read -r want EVENT REF <<< "$on"
        expect "$id step runs on $EVENT $REF" "$want" "$(field if <<< "$body")"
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

depth="$(step checkout | field fetch-depth)"
case "$depth" in
*" && '0' || '1'")
    depth=${depth%" && '0' || '1'"}
    EVENT=push REF=$BRANCH; expect "whole history on push $REF" yes "$depth"
    EVENT=push REF=$MAIN; expect "whole history on push $REF" no "$depth"
    EVENT=pull_request REF=$MERGE; expect "whole history on pull_request" no "$depth"
    ;;
*) note_fail "the gate's checkout has fetch-depth '$depth', want <a pushed branch> && '0' || '1'" ;;
esac
order="$(printf '%s\n' "$GATE" | grep -nE 'uses: (actions/checkout|dorny/paths-filter)@' | sed 's/.*uses: \([^@]*\)@.*/\1/' | tr '\n' ' ')"
if [ "$order" = "actions/checkout dorny/paths-filter dorny/paths-filter " ]; then
    echo "ok: the checkout comes before the filters"
else
    note_fail "the gate's steps are '$order': on a push the filters need the checkout before them"
fi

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
