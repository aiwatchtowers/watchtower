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
#     linux and macos) is online in the repository's runner list, OR online
#     in the organization's (the owner part of GITHUB_REPOSITORY) AND in a
#     runner group that lets this repository use it. Both lists are read:
#     GET /repos/{owner}/{repo}/actions/runners lists only the runners
#     registered to the repository itself, not the organization runners it
#     may use, and GET /orgs/{org}/actions/runners lists every organization
#     runner, whether or not its group admits this repository — a job sent to
#     a runner whose group does not admit the repository queues until GitHub
#     drops it (24 h). So an organization runner counts only when its
#     runner_group_id's group (GET /orgs/{org}/actions/runner-groups/{id}):
#       - is not restricted to selected workflows (not checked: never counts);
#       - admits the repository's visibility: a public repository needs
#         allows_public_repositories, and visibility "private" admits only
#         private and internal repositories;
#       - has visibility "all", or "selected" with the repository in
#         GET …/runner-groups/{id}/repositories.
#     Anything the picker cannot verify (no group id, a failed call, an
#     unexpected answer) leaves that group's runners out. The repository's
#     visibility comes from REPO_VISIBILITY (the event's
#     repository.visibility) or, when that is empty, GET /repos/{repo}.
#     Each list is checked on its own and only a well-formed one contributes
#     labels; a failed or malformed list contributes nothing. Lists are read
#     100 runners a page, up to 10 pages.
# Anything else — a fork, no token, both lists failing (API error, timeout,
# output that is not a runner list), no matching runner online — keeps the
# class in the cloud (fail-safe). All API calls share one deadline,
# PICK_TIMEOUT seconds from the start (whole seconds, so it ends up to a
# second early); a call left without time is not made and counts as failed.
# The script always exits 0, so the gate job never fails because of it.
#
# RUNNER_STATUS_TOKEN: a fine-grained token (resource owner the organization)
# with the organization permission "Self-hosted runners: Read-only" (the
# organization list and its runner groups) and, on each repository that
# runs the picker, "Administration: Read-only" (the repository list;
# "Metadata: Read-only" comes with it). Either part alone is enough for the
# runners registered at that level. scripts/ci-runner/README.md.
#
# Env: EVENT (github.event_name), HEAD_REPO (the pull request's
# head.repo.full_name, empty otherwise), GITHUB_REPOSITORY, GITHUB_OUTPUT,
# RUNNER_STATUS_TOKEN (may be empty), REPO_VISIBILITY (public, private,
# internal or empty), PICK_TIMEOUT (seconds for all calls together, default 20).
set -uo pipefail

CLOUD_LINUX='"ubuntu-24.04"'
CLOUD_MACOS='"macos-26"'
MAC_GENERAL='["self-hosted","wt-general"]'
MAC_SWIFT='["self-hosted","wt-swift"]'
MAX_PAGES=10

linux=$CLOUD_LINUX
macos=$CLOUD_MACOS
swift=$CLOUD_MACOS
DEADLINE=$((SECONDS + ${PICK_TIMEOUT:-20}))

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

# api <path>: one GET with RUNNER_STATUS_TOKEN, within what is left of the
# deadline; fails when none is left.
api() {
    local left=$((DEADLINE - SECONDS))
    local -a limit=()
    [ "$left" -gt 0 ] || return 1
    if command -v timeout >/dev/null; then
        limit=(timeout "$left")
    fi
    GH_TOKEN=$RUNNER_STATUS_TOKEN ${limit[@]+"${limit[@]}"} gh api "$1" 2>/dev/null
}

# list_online <api path> <what> <jq row>: prints one line per label of each
# online runner, as <jq row> renders it, page after page. Fails, with a note
# on stderr, when a call fails or times out or a page is not a runner list.
list_online() {
    local path=$1 what=$2 row=$3 body page=1 count out=""
    while :; do
        if ! body=$(api "$path?per_page=100&page=$page"); then
            echo "listing the $what runners failed" >&2
            return 1
        fi
        if ! count=$(jq -r '.runners | if type == "array" then length else error("no runner list") end' \
            <<< "$body" 2>/dev/null); then
            echo "the $what runner list did not parse" >&2
            return 1
        fi
        out="$out$(jq -r ".runners[] | select(.status == \"online\") | $row" <<< "$body" 2>/dev/null)"$'\n'
        [ "$count" -ge 100 ] && [ "$page" -lt "$MAX_PAGES" ] || break
        page=$((page + 1))
    done
    printf '%s' "$out" | grep -v '^$' || true
}

# repo_visibility: public, private or internal (fails when unknown).
repo_visibility() {
    local v=${REPO_VISIBILITY:-}
    [ -n "$v" ] || v=$(api "repos/$GITHUB_REPOSITORY" | jq -r '.visibility // empty' 2>/dev/null)
    case "$v" in
    public | private | internal) echo "$v" ;;
    *) return 1 ;;
    esac
}

# group_admits <org> <group id> <repo visibility>: the runner group lets
# GITHUB_REPOSITORY use its runners (see the header); fails when it does not
# or that cannot be verified.
group_admits() {
    local org=$1 id=$2 vis=$3 group gvis public restricted page=1 body names count
    group=$(api "orgs/$org/actions/runner-groups/$id") || return 1
    gvis=$(jq -r '.visibility' <<< "$group" 2>/dev/null) || return 1
    public=$(jq -r '.allows_public_repositories' <<< "$group" 2>/dev/null) || return 1
    restricted=$(jq -r '.restricted_to_workflows // false' <<< "$group" 2>/dev/null) || return 1
    [ "$restricted" = false ] || return 1
    if [ "$vis" = public ] && [ "$public" != true ]; then
        return 1
    fi
    case "$gvis" in
    all) return 0 ;;
    private) [ "$vis" != public ] ;;
    selected)
        while [ "$page" -le "$MAX_PAGES" ]; do
            body=$(api "orgs/$org/actions/runner-groups/$id/repositories?per_page=100&page=$page") || return 1
            count=$(jq -r '.repositories | if type == "array" then length else error("no list") end' \
                <<< "$body" 2>/dev/null) || return 1
            names=$(jq -r '.repositories[].full_name | ascii_downcase' <<< "$body" 2>/dev/null) || return 1
            if grep -qxF "$(printf '%s' "$GITHUB_REPOSITORY" | tr '[:upper:]' '[:lower:]')" <<< "$names"; then
                return 0
            fi
            [ "$count" -ge 100 ] || return 1
            page=$((page + 1))
        done
        return 1
        ;;
    *) return 1 ;;
    esac
}

# org_labels: the labels of the organization's online runners whose group
# admits this repository, one per line. Fails when the list cannot be read.
org_labels() {
    local org=${GITHUB_REPOSITORY%%/*} rows ids id vis
    rows=$(list_online "orgs/$org/actions/runners" organization \
        '(.runner_group_id | if type == "number" then tostring else "none" end) + " " + .labels[].name') || return 1
    [ -n "$rows" ] || return 0
    if ! vis=$(repo_visibility); then
        echo "the repository's visibility is unknown — organization runners left out" >&2
        return 0
    fi
    ids=$(cut -d' ' -f1 <<< "$rows" | sort -u)
    for id in $ids; do
        if [ "$id" != none ] && group_admits "$org" "$id" "$vis"; then
            grep "^$id " <<< "$rows" | cut -d' ' -f2-
        else
            echo "organization runner group ${id/none/(none)} does not admit $GITHUB_REPOSITORY or could not be checked — its runners left out" >&2
        fi
    done
}

# Lists the labels of the online runners of the repository and of its
# organization (those the repository may use), one per line. Fails when
# neither list could be read or no usable runner is online in either.
online_labels() {
    local repo org labels="" ok=0
    if repo=$(list_online "repos/$GITHUB_REPOSITORY/actions/runners" repository '.labels[].name'); then
        ok=1
        labels=$repo
    fi
    if org=$(org_labels); then
        ok=1
        labels="$labels${labels:+${org:+$'\n'}}$org"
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
