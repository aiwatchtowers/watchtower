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
#     in a runner group of the organization (the owner part of
#     GITHUB_REPOSITORY) that lets this repository use it. Both are read:
#     GET /repos/{owner}/{repo}/actions/runners lists only the runners
#     registered to the repository itself, not the organization runners it
#     may use. The organization side goes group by group: the groups from
#     GET /orgs/{org}/actions/runner-groups, and only for a group that admits
#     the repository its runners from GET …/runner-groups/{id}/runners — a
#     job sent to a runner whose group does not admit the repository queues
#     until GitHub drops it (24 h). A group admits the repository when:
#       - restricted_to_workflows is exactly false (missing, null or true:
#         never counts — selected workflows are not checked);
#       - for a public repository, allows_public_repositories is exactly true;
#       - visibility is "all"; "private" and the repository is private or
#         internal; or "selected" with the repository in
#         GET …/runner-groups/{id}/repositories. Any other visibility (or
#         none) never counts.
#     Anything the picker cannot verify (a group without an id, a failed
#     call, an unexpected answer) leaves that group's runners out. The
#     repository's visibility comes from REPO_VISIBILITY (the event's
#     repository.visibility) or, when that is empty, GET /repos/{repo}.
#     Each list is checked on its own and only a well-formed one contributes
#     labels; a failed or malformed list (any page of it) contributes
#     nothing. Lists are read 100 items a page, up to 10 pages.
# Anything else — a fork, no token, both lists failing (API error, timeout,
# output that is not a runner list), no matching runner online — keeps the
# class in the cloud (fail-safe). All API calls share one deadline,
# PICK_TIMEOUT seconds from the start (whole seconds, so it ends up to a
# second early); a call left without time is not made and counts as failed.
# The script always exits 0, so the gate job never fails because of it.
#
# What reaches the run's summary page (GitHub shows a `::warning` workflow
# command printed on stdout there; the outputs go to $GITHUB_OUTPUT, so the
# annotations never pollute them). The expected cloud fallbacks stay silent
# (a fork, a fork PR, no token, a Mac busy or offline, no runner online, a
# group that does not admit the repository, one list failing while the other
# is read: a token with only one of its two permissions). A warning is
# printed, never changing the decision, when
#   - a token is set and NO runner list could be read at all: the warning
#     names the HTTP status of the first failed call (401 expired or revoked,
#     403 missing permission or SSO, 404 invisible, another status, or "no
#     answer" for a timeout, a network error or a body that is no list) and
#     the remedy (renew RUNNER_STATUS_TOKEN, scripts/ci-runner/README.md);
#   - GitHub's response header github-authentication-token-expiration (a
#     fine-grained token's expiry, "YYYY-MM-DD HH:MM:SS UTC"; every call asks
#     for the headers with `gh api -i`, so no extra call is made) says the
#     token expires within 14 days or has expired. A token without an expiry
#     sends no header, and an unreadable value is ignored with a plain log
#     line, so neither warns. Neither the token nor a header or body is
#     ever printed.
#
# RUNNER_STATUS_TOKEN: a fine-grained token (resource owner the organization)
# with the organization permission "Self-hosted runners: Read-only" (the
# organization's runner groups and their runners and repositories) and, on each repository that
# runs the picker, "Administration: Read-only" (the repository list;
# "Metadata: Read-only" comes with it). Either part alone is enough for the
# runners registered at that level. scripts/ci-runner/README.md.
#
# Env: EVENT (github.event_name), HEAD_REPO (the pull request's
# head.repo.full_name, empty otherwise), GITHUB_REPOSITORY, GITHUB_OUTPUT,
# RUNNER_STATUS_TOKEN (may be empty), REPO_VISIBILITY (public, private,
# internal or empty), PICK_TIMEOUT (seconds for all calls together, default 20),
# PICK_NOW (epoch seconds standing in for the clock; the tests' hook).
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
EXPIRY_WARN_DAYS=14
# Facts the API calls leave for main (they run in subshells): the first failed
# call's status ("401", "timeout", "none"), the token's expiry header, and a
# marker that no runner list could be read.
STATE=$(mktemp -d "${TMPDIR:-/tmp}/ci-pick-runner.XXXXXX" 2>/dev/null) || STATE=""
cleanup() {
    [ -z "$STATE" ] || { rm -f "$STATE"/* 2>/dev/null; rmdir "$STATE" 2>/dev/null; } || true
}
trap cleanup EXIT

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

# note <name> <value>: leaves a fact for main; the first value of a name wins.
note() {
    [ -n "$STATE" ] && [ -n "$2" ] && [ ! -e "$STATE/$1" ] || return 0
    printf '%s\n' "$2" > "$STATE/$1" 2>/dev/null || true
}

# api <path>: one GET with RUNNER_STATUS_TOKEN, within what is left of the
# deadline; prints the body (the headers are read here, not printed) and fails
# when none is left or the call fails.
api() {
    local left=$((DEADLINE - SECONDS))
    local -a limit=()
    local out rc=0 hdr code
    [ "$left" -gt 0 ] || return 1
    if command -v timeout >/dev/null; then
        limit=(timeout "$left")
    fi
    out=$(GH_TOKEN=$RUNNER_STATUS_TOKEN ${limit[@]+"${limit[@]}"} gh api -i "$1" </dev/null 2>/dev/null) || rc=$?
    out=$(printf '%s\n' "$out" | tr -d '\r')
    hdr=$(printf '%s\n' "$out" | awk 'NF == 0 { exit } { print }')
    note expiry "$(printf '%s\n' "$hdr" | sed -n 's/^[Gg][Ii][Tt][Hh][Uu][Bb]-[Aa][Uu][Tt][Hh][Ee][Nn][Tt][Ii][Cc][Aa][Tt][Ii][Oo][Nn]-[Tt][Oo][Kk][Ee][Nn]-[Ee][Xx][Pp][Ii][Rr][Aa][Tt][Ii][Oo][Nn]: *//p' | head -1)"
    if [ "$rc" -ne 0 ]; then
        code=$(printf '%s\n' "$hdr" | head -1 | awk '$1 ~ /^HTTP/ && $2 ~ /^[0-9][0-9][0-9]$/ { print $2 }')
        if [ "$rc" -eq 124 ]; then
            note status timeout
        else
            note status "${code:-none}"
        fi
        return 1
    fi
    printf '%s\n' "$out" | awk 'f { print } NF == 0 && !f { f = 1 }'
}

# pages <path> <list key> <what> <jq row>: reads a paginated list (100 a
# page, up to MAX_PAGES) whose items are the array under <list key> and
# prints <jq row> for each item, one line per output. Fails, with a note on
# stderr, when a call fails or times out, or a page is not exactly one JSON
# object holding such a list (an empty or whitespace body, HTML, a non-numeric
# count) or <jq row> fails on it (any page: a part-read list is no list).
pages() {
    local path=$1 key=$2 what=$3 row=$4 body page=1 count chunk out=""
    while :; do
        if ! body=$(api "$path?per_page=100&page=$page"); then
            echo "listing the $what failed" >&2
            return 1
        fi
        if ! count=$(jq -rs --arg k "$key" 'if length == 1 and (.[0] | type) == "object" then .[0][$k] | if type == "array" then length else error("no list") end else error("not one object") end' \
            <<< "$body" 2>/dev/null) ||
            ! [[ $count =~ ^[0-9]+$ ]] ||
            ! chunk=$(jq -r --arg k "$key" ".[\$k][] | $row" <<< "$body" 2>/dev/null); then
            echo "the list of $what did not parse" >&2
            return 1
        fi
        out="$out$chunk"$'\n'
        [ "$count" -ge 100 ] && [ "$page" -lt "$MAX_PAGES" ] || break
        page=$((page + 1))
    done
    printf '%s' "$out" | grep -v '^$' || true
}

# The labels of a runner list's online runners (GET …/runners items: name,
# status, busy, labels[].name).
ONLINE_LABELS='select(.status == "online") | .labels[].name'

# repo_visibility: public, private or internal (fails when unknown).
repo_visibility() {
    local v=${REPO_VISIBILITY:-}
    [ -n "$v" ] || v=$(api "repos/$GITHUB_REPOSITORY" | jq -r '.visibility // empty' 2>/dev/null)
    case "$v" in
    public | private | internal) echo "$v" ;;
    *) return 1 ;;
    esac
}

# One line per runner group of GET /orgs/{org}/actions/runner-groups:
# "<id> <visibility> <allows_public_repositories> <restricted_to_workflows>",
# a field the answer lacks or gives in another type rendered so that
# group_admits refuses it ("none", "unknown", or JSON such as null).
GROUP_ROW='[(.id | if type == "number" then tostring else "none" end),
    (.visibility | if . == "all" or . == "selected" or . == "private" then . else "unknown" end),
    (.allows_public_repositories | tojson), (.restricted_to_workflows | tojson)] | join(" ")'

# group_admits <org> <id> <repo visibility> <group visibility> <allows public>
# <restricted>: the runner group lets GITHUB_REPOSITORY use its runners (see
# the header); fails when it does not or that cannot be verified. Only the
# exact JSON values count: restricted_to_workflows must be false, and for a
# public repository allows_public_repositories must be true.
group_admits() {
    local org=$1 id=$2 vis=$3 gvis=$4 public=$5 restricted=$6 names
    [ "$id" != none ] && [ "$restricted" = false ] || return 1
    if [ "$vis" = public ] && [ "$public" != true ]; then
        return 1
    fi
    case "$gvis" in
    all) return 0 ;;
    private) [ "$vis" != public ] ;;
    selected)
        names=$(pages "orgs/$org/actions/runner-groups/$id/repositories" repositories \
            "repositories of runner group $id" '.full_name | ascii_downcase') || return 1
        grep -qxF "$(printf '%s' "$GITHUB_REPOSITORY" | tr '[:upper:]' '[:lower:]')" <<< "$names"
        ;;
    *) return 1 ;;
    esac
}

# org_labels: the labels of the online runners of the organization's runner
# groups that admit this repository, one per line. The groups come from
# GET /orgs/{org}/actions/runner-groups and each admitted group's runners
# from GET …/runner-groups/{id}/runners, so no runner counts without its
# group being checked. Fails when the group list cannot be read; a group
# whose runner list cannot be read contributes nothing.
org_labels() {
    local org=${GITHUB_REPOSITORY%%/*} groups vis id gvis public restricted labels out=""
    groups=$(pages "orgs/$org/actions/runner-groups" runner_groups "organization runner groups" "$GROUP_ROW") ||
        return 1
    [ -n "$groups" ] || return 0
    if ! vis=$(repo_visibility); then
        echo "the repository's visibility is unknown — organization runners left out" >&2
        return 0
    fi
    while read -r id gvis public restricted; do
        if ! group_admits "$org" "$id" "$vis" "$gvis" "$public" "$restricted"; then
            echo "organization runner group ${id/none/(none)} does not admit $GITHUB_REPOSITORY or could not be checked — its runners left out" >&2
            continue
        fi
        labels=$(pages "orgs/$org/actions/runner-groups/$id/runners" runners \
            "runners of organization runner group $id" "$ONLINE_LABELS") || continue
        out="$out${out:+${labels:+$'\n'}}$labels"
    done <<< "$groups"
    [ -z "$out" ] || printf '%s\n' "$out"
}

# Lists the labels of the online runners of the repository and of its
# organization (those the repository may use), one per line. Fails when
# neither list could be read or no usable runner is online in either.
online_labels() {
    local repo org labels="" ok=0
    if repo=$(pages "repos/$GITHUB_REPOSITORY/actions/runners" runners "repository runners" "$ONLINE_LABELS"); then
        ok=1
        labels=$repo
    fi
    if org=$(org_labels); then
        ok=1
        labels="$labels${labels:+${org:+$'\n'}}$org"
    fi
    if [ "$ok" -eq 0 ]; then
        echo "no runner list could be read — cloud" >&2
        note listfail 1
        return 1
    fi
    if [ -z "$labels" ]; then
        echo "no runner online — cloud" >&2
        return 1
    fi
    printf '%s\n' "$labels"
}

# epoch_of "YYYY-MM-DD HH:MM:SS UTC": the epoch seconds of a UTC timestamp,
# by arithmetic (macOS and GNU date parse differently); fails when it is not
# one.
epoch_of() {
    local re='^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} UTC$'
    [[ $1 =~ $re ]] || return 1
    local y=$((10#${1:0:4})) m=$((10#${1:5:2})) d=$((10#${1:8:2}))
    local hh=$((10#${1:11:2})) mm=$((10#${1:14:2})) ss=$((10#${1:17:2}))
    if [ "$m" -lt 1 ] || [ "$m" -gt 12 ] || [ "$d" -lt 1 ] || [ "$d" -gt 31 ] ||
        [ "$hh" -gt 23 ] || [ "$mm" -gt 59 ] || [ "$ss" -gt 60 ]; then
        return 1
    fi
    [ "$m" -gt 2 ] || y=$((y - 1))
    local era=$((y / 400)) mp=$(((m + 9) % 12))
    local yoe=$((y - era * 400))
    local doy=$(((153 * mp + 2) / 5 + d - 1))
    local doe=$((yoe * 365 + yoe / 4 - yoe / 100 + doy))
    echo $(((era * 146097 + doe - 719468) * 86400 + hh * 3600 + mm * 60 + ss))
}

# warn <title> <message>: a workflow command for the run's summary page. The
# texts are fixed here (no token, header or body in them); a title or message
# carries no newline, percent sign, comma or colon.
warn() {
    echo "::warning title=$1::$2"
}

REMEDY="Renew the secret RUNNER_STATUS_TOKEN (scripts/ci-runner/README.md, section Renewing RUNNER_STATUS_TOKEN). Until then every job runs in the cloud."

# warn_listing_failed: no runner list could be read although a token is set.
warn_listing_failed() {
    local status=none cause
    [ -z "$STATE" ] || [ ! -s "$STATE/status" ] || status=$(cat "$STATE/status")
    case "$status" in
    401) cause="GitHub answered HTTP 401 to the runner listing: the token is expired or revoked." ;;
    403) cause="GitHub answered HTTP 403 to the runner listing: the token lacks a permission, is not authorized for the organization (SSO), or is rate limited." ;;
    404) cause="GitHub answered HTTP 404 to the runner listing: the token cannot see the repository or the organization." ;;
    timeout) cause="GitHub gave no answer to the runner listing within the time limit." ;;
    none) cause="GitHub gave no usable answer to the runner listing (a network error or an unexpected response)." ;;
    *) cause="GitHub answered HTTP $status to the runner listing." ;;
    esac
    warn "Runner picker cannot list the runners" "$cause $REMEDY"
}

# warn_expiry: the token's expiry header says it ends within EXPIRY_WARN_DAYS.
warn_expiry() {
    local raw exp now days
    [ -n "$STATE" ] && [ -s "$STATE/expiry" ] || return 0
    raw=$(cat "$STATE/expiry")
    if ! exp=$(epoch_of "$raw"); then
        echo "the token's expiry header could not be read — expiry not checked"
        return 0
    fi
    now=${PICK_NOW:-$(date -u +%s)}
    if [ "$exp" -le "$now" ]; then
        warn "RUNNER_STATUS_TOKEN has expired" "The token expired on $raw. $REMEDY"
        return 0
    fi
    days=$(((exp - now) / 86400))
    if [ "$days" -lt "$EXPIRY_WARN_DAYS" ]; then
        warn "RUNNER_STATUS_TOKEN expires soon" "The token expires on $raw (in $days days). Renew the secret RUNNER_STATUS_TOKEN before then (scripts/ci-runner/README.md, section Renewing RUNNER_STATUS_TOKEN), or every job will run in the cloud."
    fi
}

main() {
    eligible || return 0
    if [ -z "${RUNNER_STATUS_TOKEN:-}" ]; then
        echo "RUNNER_STATUS_TOKEN is not set — cloud"
        return 0
    fi
    local labels
    if labels=$(online_labels); then
        if grep -qxF wt-general <<< "$labels"; then
            linux=$MAC_GENERAL
            macos=$MAC_GENERAL
        fi
        if grep -qxF wt-swift <<< "$labels"; then
            swift=$MAC_SWIFT
        fi
    fi
    [ -z "$STATE" ] || [ ! -e "$STATE/listfail" ] || warn_listing_failed
    warn_expiry
}

main
write
exit 0
