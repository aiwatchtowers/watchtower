#!/bin/bash
# Reruns the failed jobs of a finished CI run when the only thing that went
# wrong is that GitHub had no hosted runner to give (.github/workflows/
# rerun-unacquired.yml, after every failed run of ci.yml).
#
# A job no runner takes ends after ~15 minutes as `cancelled`, with no runner
# (runner_id 0), no steps and the failure annotation in UNACQUIRED; the run
# concludes `failure`. A run cancelled by a person or by the concurrency group
# concludes `cancelled`, and its jobs carry other annotations.
#
# The failed jobs are rerun only when ALL hold:
#   - the run is ci.yml's, of a branch of this repository (not a fork's),
#     completed with `failure`, still on the attempt that triggered this, and
#     that attempt is below MAX_ATTEMPTS;
#   - every job succeeded, was skipped, or was lost as described above, and at
#     least one was lost. No other result is excused: a job that needs a lost
#     one is skipped, never failed (in ci.yml, Go Coverage has no `if`, and
#     Prune SPM build cache's always() also wants a saved cache key);
#   - the branch still points at the run's commit, and ci.yml has no later run
#     for the same branch and event. Those two share a concurrency group, so a
#     rerun of the older one would cancel the newer. Checked last, just before
#     the request; a push landing in between is not caught.
# Anything unreadable — a failed call, an unexpected answer, a list longer
# than one page, no annotation — means no rerun, with a warning that says why.
#
# The script always exits 0: its run is listed on the default branch's last
# commit, which must not turn red because of it. The CI run stays red.
#
# MAX_ATTEMPTS is 4, so at most three reruns on top of the first attempt,
# attempts started by a person included. In mid-December 2026 a run needed up
# to 4 attempts to get its Macs. Each attempt waits ~15 minutes for a runner,
# so a lasting shortage ends in about an hour.
#
# Env: RUN_ID, RUN_ATTEMPT (the finished run: github.event.workflow_run),
# GITHUB_REPOSITORY, GH_TOKEN (actions: write, checks: read, contents: read),
# DRY_RUN (non-empty: say what would happen, send nothing). To try it on any run:
#   DRY_RUN=1 RUN_ID=<id> RUN_ATTEMPT=<n> GITHUB_REPOSITORY=<owner/repo> \
#     bash scripts/ci-rerun-unacquired.sh
set -uo pipefail

UNACQUIRED='The job was not acquired by Runner of type hosted even after multiple attempts'
MAX_ATTEMPTS=4
REPO="repos/$GITHUB_REPOSITORY"

# no <reason>: an expected "not this run". unsure <reason>: could not tell.
no() {
    echo "no rerun: $1"
    exit 0
}
unsure() {
    echo "::warning::no rerun: $1"
    exit 0
}

# read_json <path> <jq program> [jq args...]: one GET, printed through the jq
# program. Fails when the call fails, the answer is not one JSON document, or
# the program fails on it.
read_json() {
    local path=$1 program=$2 body
    shift 2
    body=$(gh api "$path" </dev/null 2>/dev/null) || return 1
    jq -rs "$@" "if length == 1 then .[0] else error(\"not one document\") end | $program" \
        <<< "$body" 2>/dev/null
}

for n in "${RUN_ID:-}" "${RUN_ATTEMPT:-}"; do
    [[ $n =~ ^[0-9]+$ ]] || unsure "RUN_ID and RUN_ATTEMPT must be numbers"
done

# The run. `text` fails on a missing field, so a partial answer is no answer.
if ! run=$(read_json "$REPO/actions/runs/$RUN_ID" '
    def text: if type == "string" and . != "" then . else error("no text") end;
    (.run_attempt | if type == "number" then . else error("no attempt") end),
    (.path | text), (.status | text), (.conclusion // "none"),
    (.head_repository.full_name // "none"), (.head_sha | text),
    (.head_branch | text | @uri), (.event | text | @uri), (.created_at | text | @uri)'); then
    unsure "could not read run $RUN_ID"
fi
# One field a line, none of them with a space.
read -r attempt path status conclusion head_repo head_sha branch event created <<< "$(tr '\n' ' ' <<< "$run")"

[ "$path" = .github/workflows/ci.yml ] || no "run $RUN_ID is not ci.yml's"
[ "$head_repo" = "$GITHUB_REPOSITORY" ] || no "run $RUN_ID comes from a fork"
[ "$attempt" = "$RUN_ATTEMPT" ] || no "run $RUN_ID is already on attempt $attempt"
[ "$status" = completed ] || no "run $RUN_ID is $status"
[ "$conclusion" = failure ] || no "run $RUN_ID concluded $conclusion"
[ "$attempt" -lt "$MAX_ATTEMPTS" ] || no "attempt $attempt is the last of $MAX_ATTEMPTS; rerun by hand once there are runners"

# The jobs that neither succeeded nor were skipped, "<id> <kind> <name>" a
# line. `norunner` still needs its annotation; the other kinds end it here.
if ! jobs=$(read_json "$REPO/actions/runs/$RUN_ID/attempts/$attempt/jobs?per_page=100" '
    if (.total_count | type) != "number" or (.jobs | type) != "array" then error("no list")
    elif .total_count != (.jobs | length) then "paged"
    else .jobs[] | select(.conclusion != "success" and .conclusion != "skipped") |
        "\(.id) \(if .conclusion == "cancelled" and .runner_id == 0 and .steps == [] then "norunner"
            else .conclusion // "none" end) \(.name)"
    end'); then
    unsure "could not read the jobs of run $RUN_ID"
fi
[ "$jobs" != paged ] || unsure "run $RUN_ID has more than one page of jobs"
[ -n "$jobs" ] || no "run $RUN_ID has no job that failed or was cancelled"

while read -r id kind name; do
    case "$kind" in
    norunner) ;;
    cancelled) no "$name: cancelled after it got a runner, or its runner is unknown" ;;
    none) unsure "$name: no conclusion" ;;
    *) no "$name: $kind" ;;
    esac
done <<< "$jobs"

while read -r id kind name; do
    # Every failure annotation must be the one about the runner.
    if ! verdict=$(read_json "$REPO/check-runs/$id/annotations?per_page=100" '
        if type != "array" then error("no list")
        elif length >= 100 then "paged"
        else [.[] | select(.annotation_level == "failure") | .message] |
            if length == 0 then "silent"
            elif all(.[]; . == $want) then "lost" else "other" end
        end' --arg want "$UNACQUIRED"); then
        unsure "$name: could not read its annotations"
    fi
    case "$verdict" in
    lost) echo "$name: no hosted runner took it" ;;
    other) no "$name: cancelled for another reason" ;;
    silent) unsure "$name: cancelled, and no annotation says why" ;;
    *) unsure "$name: more than one page of annotations" ;;
    esac
done <<< "$jobs"

if ! tip=$(read_json "$REPO/branches/$branch" '.commit.sha | strings') || [ -z "$tip" ]; then
    unsure "could not read the run's branch"
fi
[ "$tip" = "$head_sha" ] || no "the branch has a newer commit"

# Runs created since this one, itself included (a rerun keeps created_at).
if ! since=$(read_json "$REPO/actions/workflows/ci.yml/runs?branch=$branch&event=$event&created=%3E%3D$created&per_page=100" '
    if (.total_count | type) != "number" or (.workflow_runs | type) != "array" then error("no list")
    elif any(.workflow_runs[]; .id == $id) | not then error("this run is missing")
    elif .total_count != (.workflow_runs | length) then error("a partial list")
    else .total_count end' --argjson id "$RUN_ID"); then
    unsure "could not tell whether the branch has a newer run"
fi
[ "$since" = 1 ] || no "the branch has a newer run"

if [ -n "${DRY_RUN:-}" ]; then
    echo "dry run: would rerun the failed jobs of run $RUN_ID (attempt $attempt of $MAX_ATTEMPTS)"
    exit 0
fi
echo "rerunning the failed jobs of run $RUN_ID (attempt $attempt of $MAX_ATTEMPTS)"
gh api --method POST "$REPO/actions/runs/$RUN_ID/rerun-failed-jobs" </dev/null >/dev/null ||
    echo "::warning::GitHub refused to rerun run $RUN_ID"
exit 0
