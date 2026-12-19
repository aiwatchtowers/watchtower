#!/bin/bash
# Tests for scripts/ci-rerun-unacquired.sh (.github/workflows/
# rerun-unacquired.yml): which finished CI runs get their failed jobs rerun.
#
# `gh` is a stub first in PATH: it logs its arguments and prints, by path,
# the run STUB_RUN, the attempt's jobs STUB_JOBS, job <id>'s annotations
# STUB_ANN_<id>, the branch STUB_BRANCH and the runs since this one
# STUB_RUNS (FAIL → exits 1; unset annotations → []). The fixtures keep the
# shapes GitHub returned for real runs: a job no runner took is `cancelled`
# with runner_id 0 and no steps, in a run that concluded `failure`.
#
# Covers: a lost job alone, two of them, lost jobs beside skipped dependents
# → rerun; a real failure alone or beside a lost job, a timeout, a cancelled
# run, a job cancelled any other way, a forged annotation → no rerun; a newer
# commit or a newer run → no rerun; the attempt bound; a run already rerun or
# still going; a fork, another workflow; every API call failing or answering
# junk, missing annotations, a job list over one page → no rerun with a
# warning; branch names are URL-encoded; dry run posts nothing; the workflow
# file's permissions, trigger and checkout.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="$ROOT/scripts/ci-rerun-unacquired.sh"
WORKFLOW="$ROOT/.github/workflows/rerun-unacquired.yml"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

if ! bash -n "$SCRIPT"; then
    echo "FAIL: ci-rerun-unacquired.sh does not parse"
    exit 1
fi
if ! command -v jq >/dev/null; then
    echo "FAIL: jq is required by ci-rerun-unacquired.sh"
    exit 1
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/ci-rerun-unacquired-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
cat > "$TMP/bin/gh" <<'STUB'
#!/bin/bash
echo "gh $*" >> "$STUB_LOG"
[ "$1" = api ] || exit 2
shift
if [ "$1" = --method ]; then
    [ "$2 $3" = "POST repos/acme/repo/actions/runs/77/rerun-failed-jobs" ] || exit 2
    [ "$STUB_POST" != FAIL ] || exit 1
    [ "$STUB_POST" != HANG ] || exec sleep 30
    exit 0
fi
# STUB_HANG=<path suffix>: a GET of that path never answers (exec, so the
# process `timeout` kills is the sleep itself and nothing is left behind).
if [ -n "${STUB_HANG:-}" ] && [[ $1 == *"$STUB_HANG" ]]; then exec sleep 30; fi
# STUB_FLAKY=<path suffix>:<n>: the first n GETs of that path fail.
if [ -n "${STUB_FLAKY:-}" ] && [[ $1 == *"${STUB_FLAKY%:*}" ]]; then
    c=$(cat "$STUB_CNT" 2>/dev/null || echo 0)
    if [ "$c" -lt "${STUB_FLAKY##*:}" ]; then
        echo $((c + 1)) > "$STUB_CNT"
        echo "gh: flaky (HTTP 503)" >&2
        exit 1
    fi
fi
case "$1" in
repos/acme/repo/actions/runs/77) body=$STUB_RUN ;;
repos/acme/repo/actions/runs/77/attempts/*/jobs\?per_page=100) body=$STUB_JOBS ;;
repos/acme/repo/check-runs/*/annotations\?per_page=100)
    id=${1#repos/acme/repo/check-runs/}
    var=STUB_ANN_${id%%/*}
    body=${!var:-[]}
    ;;
repos/acme/repo/branches/*) body=$STUB_BRANCH ;;
repos/acme/repo/actions/workflows/ci.yml/runs\?*) body=$STUB_RUNS ;;
*) exit 2 ;;
esac
if [ "$body" = FAIL ]; then
    echo "gh: Server Error (HTTP 502)" >&2
    exit 1
fi
printf '%s\n' "$body"
STUB
chmod +x "$TMP/bin/gh"
# A `timeout` for hosts without coreutils' (stock macOS); like the real one,
# it exits 124 when it had to kill.
if ! command -v timeout >/dev/null; then
    cat > "$TMP/bin/timeout" <<'EOF'
#!/bin/bash
secs=$1; shift
"$@" & child=$!
( sleep "$secs"; kill "$child" 2>/dev/null ) & watcher=$!
wait "$child"; rc=$?
if kill "$watcher" 2>/dev/null; then exit "$rc"; fi
exit 124
EOF
    chmod +x "$TMP/bin/timeout"
fi

# run_json [jq edit]: the finished run, optionally changed.
run_json() {
    jq -nc '{id: 77, path: ".github/workflows/ci.yml", event: "push", status: "completed",
        conclusion: "failure", run_attempt: 1, head_branch: "main", head_sha: "aaa111",
        created_at: "2026-12-17T21:34:23Z", head_repository: {full_name: "acme/repo"}} | '"${1:-.}"
}
# job <id> <name> <conclusion>: a job that ran; lost <id> <name>: one no
# runner took, or that was cancelled while queued.
job() {
    printf '{"id":%s,"name":"%s","status":"completed","conclusion":"%s","runner_id":1000,"steps":[{"name":"x"}]}' "$1" "$2" "$3"
}
lost() {
    printf '{"id":%s,"name":"%s","status":"completed","conclusion":"cancelled","runner_id":0,"steps":[]}' "$1" "$2"
}
jobs() {
    local IFS=,
    printf '{"total_count":%d,"jobs":[%s]}' "$#" "$*"
}
runs() { # run id...
    local out="" id
    for id in "$@"; do
        out="$out${out:+,}{\"id\":$id,\"run_attempt\":${RUNS_ATTEMPT:-1},\"status\":\"completed\",\"conclusion\":\"failure\"}"
    done
    printf '{"total_count":%d,"workflow_runs":[%s]}' "$#" "$out"
}
UNACQUIRED='[{"annotation_level":"failure","message":"The job was not acquired by Runner of type hosted even after multiple attempts"},{"annotation_level":"notice","message":"Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times."}]'
REWORDED='[{"annotation_level":"failure","message":"No runner was available for this job\r\n::error::injected 100%"}]'
SUPERSEDED='[{"annotation_level":"failure","message":"Canceling since a higher priority waiting request for ci-push-main exists"},{"annotation_level":"failure","message":"The operation was canceled."}]'
GATE=$(job 1 "Dedupe gate" success)

reset() {
    export STUB_RUN STUB_JOBS STUB_BRANCH STUB_RUNS STUB_POST="" STUB_FLAKY="" STUB_HANG="" STUB_CNT="$TMP/cnt"
    T_PAUSE="" T_BUDGET="" T_LIMIT=""
    rm -f "$TMP/cnt"
    export STUB_ANN_2=$UNACQUIRED STUB_ANN_3=$UNACQUIRED STUB_ANN_4='[]'
    STUB_RUN=$(run_json)
    STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Swift Test')")
    STUB_BRANCH='{"name":"main","commit":{"sha":"aaa111"}}'
    STUB_RUNS=$(runs 77)
    ATTEMPT=1
    DRY=""
}
# check <name> <rerun|none> <text the output must contain>; then reset.
check() {
    local rc=0 posts
    : > "$TMP/log"
    STUB_LOG="$TMP/log" PATH="$TMP/bin:$PATH" GITHUB_REPOSITORY=acme/repo GH_TOKEN=t RETRY_PAUSE=${T_PAUSE:-0} BUDGET=$T_BUDGET CALL_LIMIT=$T_LIMIT \
        RUN_ID=77 RUN_ATTEMPT=$ATTEMPT DRY_RUN=$DRY \
        "$BASH" "$SCRIPT" > "$TMP/out" 2>&1 || rc=$?
    posts=$(grep -c -- '--method POST' "$TMP/log" || true)
    [ "$rc" -eq 0 ] || note_fail "$1: exit $rc"
    case "$2" in
    rerun) [ "$posts" -eq 1 ] || note_fail "$1: $posts reruns, want 1: $(cat "$TMP/out")" ;;
    none) [ "$posts" -eq 0 ] || note_fail "$1: rerun requested" ;;
    esac
    grep -qF -- "$3" "$TMP/out" || note_fail "$1: output lacks '$3': $(cat "$TMP/out")"
    cp "$TMP/log" "$TMP/last-log"
    cp "$TMP/out" "$TMP/last-out"
    reset
}
reset

# Reruns.
check "one lost job" rerun "rerunning"
# The staleness checks come last, right before the request.
[ "$(tail -2 "$TMP/last-log" | head -1 | grep -c 'workflows/ci.yml/runs')" -eq 1 ] ||
    note_fail "the newer-run check is not the last call before the rerun"
STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Swift Test')" "$(lost 3 'Mobile App')" "$(job 4 'Go Coverage (merged)' skipped)")
check "two lost jobs and a skipped dependent" rerun "rerunning"
STUB_RUN=$(run_json '.run_attempt = 3'); ATTEMPT=3; STUB_RUNS=$(RUNS_ATTEMPT=3 runs 77)
check "attempt 3" rerun "rerunning"
grep -q 'attempts/3/jobs' "$TMP/last-log" || note_fail "the jobs were not read from the finished attempt"
STUB_RUN=$(run_json '.event = "pull_request" | .head_branch = "fix/a&b#c"')
check "a pull request from this repository" rerun "rerunning"
grep -q 'branches/fix%2Fa%26b%23c$' "$TMP/last-log" || note_fail "branch path not encoded: $(cat "$TMP/last-log")"
grep -q 'branch=fix%2Fa%26b%23c&event=pull_request&created=%3E%3D2026-12-17T21%3A34%3A23Z' "$TMP/last-log" ||
    note_fail "run list query wrong: $(cat "$TMP/last-log")"

# Real failures and cancellations.
STUB_JOBS=$(jobs "$GATE" "$(job 4 'Mobile App' failure)")
check "a real failure" none "Mobile App: failure"
STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Mobile App')" "$(job 4 'Swift Test' failure)")
check "a real failure beside a lost job" none "Swift Test: failure"
STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Mobile App')" "$(job 4 'Swift Test' timed_out)")
check "a timeout beside a lost job" none "Swift Test: timed_out"
STUB_RUN=$(run_json '.conclusion = "cancelled"')
check "a cancelled run" none "concluded cancelled"
STUB_RUN=$(run_json '.conclusion = "success"')
check "a green run" none "concluded success"
STUB_JOBS=$(jobs "$GATE" "$(job 4 'Swift Test' cancelled)"); STUB_ANN_4=$SUPERSEDED
check "a job cancelled while running" none "Swift Test: cancelled after it got a runner"
STUB_ANN_2=$SUPERSEDED
check "a job superseded while queued" none "Swift Test: cancelled for another reason"
STUB_ANN_2=$(jq -nc --argjson a "$UNACQUIRED" --argjson b "$SUPERSEDED" '$a + $b')
check "a lost job also cancelled" none "Swift Test: cancelled for another reason"
STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Mobile App')" "$(lost 4 'Swift Test')"); STUB_ANN_4=$SUPERSEDED
check "one job lost, one superseded" none "Swift Test: cancelled for another reason"
STUB_JOBS=$(jobs "$GATE" "$(job 2 'Swift Test' failure)")
check "a failing job printing the annotation" none "Swift Test: failure"
STUB_JOBS=$(jobs "$GATE" "$(job 2 'Swift Test' cancelled)")
check "a cancelled job printing the annotation" none "Swift Test: cancelled after it got a runner"
STUB_JOBS=$(jobs "$GATE")
check "a failed run with no failed job" none "no job"

# Superseded runs.
STUB_BRANCH='{"name":"main","commit":{"sha":"bbb222"}}'
check "a newer commit" none "newer commit"
STUB_RUNS=$(runs 78 77)
check "a newer run" none "newer run"

# A text we do not know on a job no runner took is a warning, not a quiet no.
STUB_ANN_2=$REWORDED
check "a reworded annotation" none "::warning::no rerun: Swift Test: its failure annotation differs from the expected one"
[ "$(grep -c '^::' "$TMP/last-out")" -eq 1 ] || note_fail "the reworded message leaks into a workflow command: $(cat "$TMP/last-out")"

# The run moved on between the first read and the last one.
STUB_RUNS='{"total_count":1,"workflow_runs":[{"id":77,"run_attempt":2,"status":"completed","conclusion":"failure"}]}'
check "rerun by a person meanwhile" none "no rerun: run 77 changed"
STUB_RUNS='{"total_count":1,"workflow_runs":[{"id":77,"run_attempt":1,"status":"in_progress","conclusion":null}]}'
check "the run is in progress again" none "no rerun: run 77 changed"
STUB_RUNS='{"total_count":1,"workflow_runs":[{"id":77,"run_attempt":1,"status":"completed","conclusion":"success"}]}'
check "the run is green now" none "no rerun: run 77 changed"

# A failed GET is tried again, up to 3 tries; the POST never is.
STUB_FLAKY=runs/77:2
check "a GET failing twice" rerun "rerunning"
[ "$(grep -c 'api repos/acme/repo/actions/runs/77$' "$TMP/last-log")" -eq 3 ] || note_fail "want 3 tries of the run read"
STUB_FLAKY=runs/77:3
check "a GET failing thrice" none "::warning::no rerun: could not read run 77"
[ "$(grep -c 'api repos/acme/repo/actions/runs/77$' "$TMP/last-log")" -eq 3 ] || note_fail "want 3 tries, no more"
STUB_POST=FAIL
check "the POST is not repeated" rerun "::warning::GitHub refused"
[ "$(grep -c -- '--method POST' "$TMP/last-log")" -eq 1 ] || note_fail "POST repeated"

# A known text beside an unknown one is not a known cancellation.
STUB_ANN_2=$(jq -nc --argjson b "$SUPERSEDED" '$b + [{"annotation_level":"failure","message":"Something new"}]')
check "a known cancellation beside a new text" none "::warning::no rerun: Swift Test: its failure annotation differs"
STUB_ANN_2=$(jq -nc --argjson a "$UNACQUIRED" '$a + [{"annotation_level":"failure","message":"Something new"}]')
check "the runner text beside a new text" none "::warning::no rerun: Swift Test: its failure annotation differs"

# A call that hangs is cut at CALL_LIMIT (exit 124 named); the budget stops
# the tries. Tiny limits, a couple of seconds in all.
STUB_HANG=runs/77; T_LIMIT=0.4
check "a hanging GET" none "::warning::no rerun: could not read run 77"
grep -q 'failed (try 1 of 3, exit 124: timed out)' "$TMP/last-out" || note_fail "the timeout is not named: $(cat "$TMP/last-out")"
[ "$(grep -c 'api repos/acme/repo/actions/runs/77$' "$TMP/last-log")" -eq 3 ] || note_fail "a hung GET was not tried 3 times"
STUB_HANG=runs/77; T_LIMIT=0.4; T_PAUSE=1; T_BUDGET=1
check "the budget runs out" none "out of time"
[ "$(grep -c 'api repos/acme/repo/actions/runs/77$' "$TMP/last-log")" -eq 1 ] || note_fail "the budget did not stop the tries"
STUB_POST=HANG; T_LIMIT=0.4
check "a hanging POST" rerun "::warning::the request to rerun run 77 timed out; it may have been accepted"
! grep -q 'refused' "$TMP/last-out" || note_fail "a timeout is called a refusal"

# The cause of an unreadable answer reaches the log.
STUB_RUN=FAIL
check "the HTTP status is shown" none "HTTP 502"
STUB_RUN='{}'
check "a jq failure is told apart" none "could not parse the answer"

# Bounds and eligibility.
STUB_RUN=$(run_json '.run_attempt = 4'); ATTEMPT=4
check "the attempt bound" none "attempt 4"
STUB_RUN=$(run_json '.run_attempt = 2')
check "already rerun by someone" none "already on attempt 2"
STUB_RUN=$(run_json '.status = "in_progress" | .conclusion = null')
check "a run still going" none "in_progress"
STUB_RUN=$(run_json '.head_repository.full_name = "someone/repo"')
check "a fork" none "fork"
STUB_RUN=$(run_json '.head_repository = null')
check "a deleted fork" none "fork"
STUB_RUN=$(run_json '.path = ".github/workflows/release.yml"')
check "another workflow" none "not ci.yml"

# What cannot be read is never guessed.
for junk in FAIL '' '<html>' '{}' '[]' '{} {}'; do
    STUB_RUN=$junk; check "run: $junk" none "::warning::"
    STUB_JOBS=$junk; check "jobs: $junk" none "::warning::"
    STUB_BRANCH=$junk; check "branch: $junk" none "::warning::"
    STUB_RUNS=$junk; check "runs: $junk" none "::warning::"
done
for junk in FAIL '<html>' '{}' '[]' '[] []' '[{"annotation_level":"notice","message":"Due to capacity"}]' '[{}]'; do
    STUB_ANN_2=$junk; check "annotations: $junk" none "::warning::"
done
STUB_ANN_2=$(jq -c '. as $a | [range(50)] | map($a[]) ' <<< "$UNACQUIRED")
check "annotations over one page" none "::warning::"
STUB_RUN=$(run_json 'del(.head_branch)')
check "a run without a branch" none "::warning::"
STUB_RUN=$(run_json '.run_attempt = null')
check "a run without an attempt" none "::warning::"
STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Swift Test')" | jq -c '.total_count = 101')
check "a job list over one page" none "more than one page"
STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Swift Test')" | jq -c 'del(.jobs[1].conclusion)')
check "a job without a conclusion" none "Swift Test: no conclusion"
STUB_JOBS=$(jobs "$GATE" "$(lost 2 'Swift Test')" | jq -c 'del(.jobs[1].runner_id)')
check "a job without a runner id" none "Swift Test: cancelled after it got a runner, or"
STUB_RUNS=$(runs)
check "a run list without this run" none "::warning::"
STUB_RUNS=$(runs 77 | jq -c '.total_count = 2')
check "a short run list" none "::warning::"
for bad in '' 'x' '1/../2'; do
    ATTEMPT=$bad; check "RUN_ATTEMPT '$bad'" none "::warning::"
done

STUB_POST=FAIL
check "the rerun request refused" rerun "::warning::"
DRY=1
check "dry run" none "dry run: would rerun"

# The workflow: CI only, no more rights than the calls need, nothing of the
# triggering branch checked out or expanded into a shell line.
code=$(sed -E 's/(^|[[:space:]])#.*$//' "$WORKFLOW")
grep -qF 'workflows: [CI]' <<< "$code" || note_fail "the workflow follows more than CI"
perms=$(awk '/^ *permissions:/ { on = 1; next } on && /: (read|write|none) *$/ { $1 = $1; print; next } { on = 0 }' <<< "$code" | sort | paste -sd, -)
[ "$perms" = "actions: write,checks: read,contents: read" ] || note_fail "workflow permissions: $perms"
if grep -Eq 'ref:|repository: |download-artifact|secrets\.|head_branch|head_sha|display_title|head_commit' <<< "$code"; then
    note_fail "the workflow takes something from the triggering run's branch"
fi
[ "$(grep -E '^ *(- )?run:' <<< "$code" | sed 's/^ *//' | grep -v '^run: echo "::warning::')" = "run: bash scripts/ci-rerun-unacquired.sh" ] ||
    note_fail "the workflow runs more than the script"
# A broken checkout must not turn the helper's own run red.
[ "$(grep -c 'continue-on-error: true' <<< "$code")" -eq 2 ] || note_fail "checkout and script steps need continue-on-error: true"
grep -qF "if: steps.checkout.outcome == 'success'" <<< "$code" || note_fail "the script runs without a checkout"
# Each step has its own timeout, and together they fit in the job's.
job_to=$(grep -E '^    timeout-minutes: [0-9]+' <<< "$code" | sed -E 's/.*: //')
step_n=$(grep -cE '^        timeout-minutes: [0-9]+' <<< "$code" || true)
step_sum=$(grep -E '^        timeout-minutes: [0-9]+' <<< "$code" | sed -E 's/.*: //' | awk '{ n += $1 } END { print n }')
[ "$step_n" -eq 2 ] || note_fail "both steps need their own timeout-minutes"
[ "${step_sum:-99}" -lt "${job_to:-0}" ] || note_fail "the step timeouts (${step_sum:-none}) do not fit under the job's (${job_to:-none})"
grep -qF "if: steps.checkout.outcome != 'success'" <<< "$code" || note_fail "no warning when the checkout fails"

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "OK"
