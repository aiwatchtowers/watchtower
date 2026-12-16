#!/bin/bash
# CI runner picker (.github/workflows/ci.yml, job `gate`, step `pick`; and
# release.yml's `pick-runner`, which reads only `swifttest`): says where each
# class of job runs and writes its `runs-on` value as JSON to $GITHUB_OUTPUT:
#
#   linux — the jobs that run on ubuntu-24.04 in the cloud
#   macos — Swift Lint + Kit Test (macos-26 in the cloud)
#   swifttest — Swift Test (macos-26 in the cloud); on the Mac its one wt-swift
#               runner keeps WatchtowerDesktop/.build warm between runs
#
# Mobile App is not a class: it always runs in the cloud (a simulator needs
# a window server; scripts/ci-runner/README.md).
#
# A class goes to the owner's Mac (self-hosted runners set up by
# scripts/ci-runner/setup-mac-runner.sh) only when ALL hold:
#   - the event is a push or workflow_dispatch, or a pull_request whose head
#     branch lives in this repository (never a fork);
#   - RUNNER_STATUS_TOKEN is set (GITHUB_TOKEN cannot list runners);
#   - a runner with the class's label (wt-swift for swifttest, wt-general for
#     linux and macos) is online in the repository's runner list OR in the
#     organization's (the owner part of GITHUB_REPOSITORY). Both are read:
#     GET /repos/{owner}/{repo}/actions/runners lists only the runners
#     registered to the repository itself ("configured in a repository"), not
#     the organization runners the repository may use, so runners set up with
#     `setup-mac-runner.sh --org` show only in GET /orgs/{org}/actions/runners.
#     Each list is checked on its own and only a well-formed one contributes
#     labels; a failed or malformed list contributes nothing.
# Anything else — a fork, no token, both lists failing (API error, timeout,
# output that is not a runner list), no matching runner online — keeps the
# class in the cloud (fail-safe). The script always exits 0, so the gate job
# never fails because of it.
#
# RUNNER_STATUS_TOKEN needs, for the organization list, the organization
# permission "Self-hosted runners: Read-only" (fine-grained token) or the
# admin:org scope (classic token); for the repository list, the repository
# permission "Administration: Read-only" (fine-grained) or the repo scope
# (classic). Either one is enough for the runners registered at that level.
#
# Env: EVENT (github.event_name), HEAD_REPO (the pull request's
# head.repo.full_name, empty otherwise), GITHUB_REPOSITORY, GITHUB_OUTPUT,
# RUNNER_STATUS_TOKEN (may be empty), PICK_TIMEOUT (seconds, default 20).
set -uo pipefail

CLOUD_LINUX='"ubuntu-24.04"'
CLOUD_MACOS='"macos-26"'
MAC_GENERAL='["self-hosted","wt-general"]'
MAC_SWIFT='["self-hosted","wt-swift"]'

linux=$CLOUD_LINUX
macos=$CLOUD_MACOS
swift=$CLOUD_MACOS

write() {
    {
        echo "linux=$linux"
        echo "macos=$macos"
        echo "swifttest=$swift"
    } >> "$GITHUB_OUTPUT"
    echo "runs-on: linux=$linux macos=$macos swifttest=$swift"
}

eligible() {
    case "$EVENT" in
    push | workflow_dispatch) return 0 ;;
    pull_request)
        if [ -n "${HEAD_REPO:-}" ] && [ "$HEAD_REPO" = "$GITHUB_REPOSITORY" ]; then
            return 0
        fi
        echo "pull request from ${HEAD_REPO:-an unknown repository} — cloud"
        return 1
        ;;
    esac
    echo "event $EVENT — cloud"
    return 1
}

# list_online <api path> <what>: prints the labels of the online runners in
# one runner list, one per line (nothing when none is online). Fails, with a
# note on stderr, when the call fails or times out or the body is not a
# runner list.
list_online() {
    local path=$1 what=$2 body
    local -a limit=()
    if command -v timeout >/dev/null; then
        limit=(timeout "${PICK_TIMEOUT:-20}")
    fi
    if ! body=$(GH_TOKEN=$RUNNER_STATUS_TOKEN ${limit[@]+"${limit[@]}"} gh api \
        "$path?per_page=100" 2>/dev/null); then
        echo "listing the $what runners failed" >&2
        return 1
    fi
    if ! jq -r '.runners | if type == "array" then . else error("no runner list") end
        | .[] | select(.status == "online") | .labels[].name' <<< "$body" 2>/dev/null; then
        echo "the $what runner list did not parse" >&2
        return 1
    fi
}

# Lists the labels of the online runners of the repository and of its
# organization, one per line. Fails when neither list could be read or no
# runner is online in either.
online_labels() {
    local repo org labels="" ok=0
    if repo=$(list_online "repos/$GITHUB_REPOSITORY/actions/runners" repository); then
        ok=1
        labels=$repo
    fi
    if org=$(list_online "orgs/${GITHUB_REPOSITORY%%/*}/actions/runners" organization); then
        ok=1
        labels="$labels${labels:+$'\n'}$org"
    fi
    if [ "$ok" -eq 0 ]; then
        echo "no runner list could be read — cloud" >&2
        return 1
    fi
    if [ -z "$labels" ]; then
        echo "no runner online — cloud" >&2
        return 1
    fi
    printf '%s\n' "$labels"
}

main() {
    eligible || return 0
    if [ -z "${RUNNER_STATUS_TOKEN:-}" ]; then
        echo "RUNNER_STATUS_TOKEN is not set — cloud"
        return 0
    fi
    local labels
    labels=$(online_labels) || return 0
    if grep -qxF wt-general <<< "$labels"; then
        linux=$MAC_GENERAL
        macos=$MAC_GENERAL
    fi
    if grep -qxF wt-swift <<< "$labels"; then
        swift=$MAC_SWIFT
    fi
}

main
write
exit 0
