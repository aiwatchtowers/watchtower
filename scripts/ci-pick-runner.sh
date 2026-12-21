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
# Two `::warning` annotations may reach the run's summary page; neither
# changes the decision:
#   - a list call failed (repository runners, runner groups, an admitted
#     group's runners or repositories) and a class ended up in the cloud: the
#     first failure's cause, the classes and the remedy;
#   - the token expires within 14 days or has expired, by the response header
#     github-authentication-token-expiration (`gh api -i` shows it, so no
#     extra call; a token without an expiry sends none).
# Every other fallback is expected and silent. The token and the answers'
# bodies are never printed.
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
# PICK_NOW (epoch seconds standing in for the clock; the tests' hook),
# PICK_CLOCK (a file holding the seconds since the start, read in place of
# bash's SECONDS for the shared deadline; the tests' hook).
set -uo pipefail

CLOUD_LINUX='"ubuntu-24.04"'
CLOUD_MACOS='"macos-26"'
MAC_GENERAL='["self-hosted","wt-general"]'
MAC_SWIFT='["self-hosted","wt-swift"]'
MAX_PAGES=10

linux=$CLOUD_LINUX
macos=$CLOUD_MACOS
swift=$CLOUD_MACOS
# tick: sets elapsed to the seconds since the start.
tick() {
    elapsed=$SECONDS
    [ -z "${PICK_CLOCK:-}" ] || read -r elapsed < "$PICK_CLOCK"
}
tick
DEADLINE=$((elapsed + ${PICK_TIMEOUT:-20}))
EXPIRY_WARN_DAYS=14
# The directory of the facts the API calls leave for main's warnings (they run
# in subshells): "failure", the first failed list call's status as api prints
# it, and "expiry", the token's expiry header. Empty: no warnings.
STATE=""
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
# deadline; prints the body. When the call fails or no time is left, fails and
# prints why instead: the HTTP status, "timeout" or "none" (no usable answer).
api() {
    local -a limit=()
    local elapsed left out rc=0 code
    tick
    left=$((DEADLINE - elapsed))
    if [ "$left" -le 0 ]; then
        echo timeout
        return 1
    fi
    if command -v timeout >/dev/null; then
        limit=(timeout "$left")
    fi
    out=$(GH_TOKEN=$RUNNER_STATUS_TOKEN ${limit[@]+"${limit[@]}"} gh api -i "$1" </dev/null 2>/dev/null) || rc=$?
    out=$(printf '%s\n' "$out" | tr -d '\r')
    # The headers end at the first blank line. Each awk reads to the end: one
    # that stopped early would break printf's pipe.
    note expiry "$(printf '%s\n' "$out" | awk 'NF == 0 { body = 1 }
        !body && tolower($1) == "github-authentication-token-expiration:" && !seen++ { sub(/^[^:]*: */, ""); print }')"
    if [ "$rc" -eq 124 ]; then
        echo timeout
        return 1
    elif [ "$rc" -ne 0 ]; then
        # A 2xx here is an answer cut short.
        code=$(printf '%s\n' "$out" | awk 'NR == 1 && $1 ~ /^HTTP/ && $2 ~ /^[013-9][0-9][0-9]$/ { print $2 }')
        echo "${code:-none}"
        return 1
    fi
    printf '%s\n' "$out" | awk 'body { print } NF == 0 { body = 1 }'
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
            note failure "$body"
            echo "listing the $what failed" >&2
            return 1
        fi
        if ! count=$(jq -rs --arg k "$key" 'if length == 1 and (.[0] | type) == "object" then .[0][$k] | if type == "array" then length else error("no list") end else error("not one object") end' \
            <<< "$body" 2>/dev/null) ||
            ! [[ $count =~ ^[0-9]+$ ]] ||
            ! chunk=$(jq -r --arg k "$key" ".[\$k][] | $row" <<< "$body" 2>/dev/null); then
            note failure none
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
        return 1
    fi
    if [ -z "$labels" ]; then
        echo "no runner online — cloud" >&2
        return 1
    fi
    printf '%s\n' "$labels"
}

# epoch_of "YYYY-MM-DD HH:MM:SS <zone>": the epoch seconds of a token's expiry
# header, by arithmetic (macOS and GNU date parse differently); fails when it
# is not one. GitHub sends the zone as "UTC" or as an offset such as "+0200".
epoch_of() {
    local re='^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} (UTC|[+-][0-9]{4})$'
    [[ $1 =~ $re ]] || return 1
    local y=$((10#${1:0:4})) m=$((10#${1:5:2})) d=$((10#${1:8:2}))
    local hh=$((10#${1:11:2})) mm=$((10#${1:14:2})) ss=$((10#${1:17:2}))
    local zone=${1:20} zh=0 zm=0 offset
    if [ "$zone" != UTC ]; then
        zh=$((10#${zone:1:2})) zm=$((10#${zone:3:2}))
    fi
    if [ "$m" -lt 1 ] || [ "$m" -gt 12 ] || [ "$d" -lt 1 ] || [ "$d" -gt 31 ] ||
        [ "$hh" -gt 23 ] || [ "$mm" -gt 59 ] || [ "$ss" -gt 60 ] ||
        [ "$zh" -gt 23 ] || [ "$zm" -gt 59 ]; then
        return 1
    fi
    offset=$((zh * 3600 + zm * 60))
    [ "${zone:0:1}" != - ] || offset=$((-offset))
    [ "$m" -gt 2 ] || y=$((y - 1))
    local era=$((y / 400)) mp=$(((m + 9) % 12))
    local yoe=$((y - era * 400))
    local doy=$(((153 * mp + 2) / 5 + d - 1))
    local doe=$((yoe * 365 + yoe / 4 - yoe / 100 + doy))
    echo $(((era * 146097 + doe - 719468) * 86400 + hh * 3600 + mm * 60 + ss - offset))
}

# warn <title> <message>: a workflow command for the run's summary page. A
# title holds no comma or colon (they would end it); neither part holds a
# newline or a percent sign.
warn() {
    echo "::warning title=$1::$2"
}

RENEW="Renew the secret RUNNER_STATUS_TOKEN (scripts/ci-runner/README.md, section Renewing RUNNER_STATUS_TOKEN)."

# warn_listing: a list call failed and a class has no Mac runner.
warn_listing() {
    local status cause remedy=$RENEW lost
    [ -s "$STATE/failure" ] || return 0
    if [ "$linux" = "$CLOUD_LINUX" ] && [ "$swift" = "$CLOUD_MACOS" ]; then
        lost="wt-general or wt-swift is in the lists that were read, so their jobs run in the cloud."
    elif [ "$linux" = "$CLOUD_LINUX" ]; then
        lost="wt-general is in the lists that were read, so its jobs run in the cloud."
    elif [ "$swift" = "$CLOUD_MACOS" ]; then
        lost="wt-swift is in the lists that were read, so its jobs run in the cloud."
    else
        return 0
    fi
    status=$(cat "$STATE/failure")
    case "$status" in
    401) cause="GitHub answered HTTP 401 to a runner listing: the token is expired or revoked." ;;
    403) cause="GitHub answered HTTP 403 to a runner listing: the token lacks a permission, is not authorized for the organization (SSO), or is rate limited." ;;
    404) cause="GitHub answered HTTP 404 to a runner listing: the token cannot see the repository or the organization." ;;
    *)
        remedy="Check RUNNER_STATUS_TOKEN only if this repeats (scripts/ci-runner/README.md, section Renewing RUNNER_STATUS_TOKEN)."
        case "$status" in
        timeout) cause="GitHub gave no answer to a runner listing within the time limit." ;;
        none) cause="GitHub gave no usable answer to a runner listing (a network error or an unexpected response)." ;;
        *) cause="GitHub did not answer a runner listing properly (HTTP $status)." ;;
        esac
        ;;
    esac
    warn "Runner picker could not list all runners" "$cause No online runner labelled $lost $remedy"
}

# warn_expiry: the token's expiry header says it ends within EXPIRY_WARN_DAYS.
warn_expiry() {
    local raw exp now days
    [ -s "$STATE/expiry" ] || return 0
    raw=$(cat "$STATE/expiry")
    if ! exp=$(epoch_of "$raw"); then
        echo "the token's expiry header could not be read — expiry not checked"
        return 0
    fi
    now=${PICK_NOW:-$(date -u +%s)}
    if [ "$exp" -le "$now" ]; then
        warn "RUNNER_STATUS_TOKEN has expired" "The token expired on $raw. $RENEW"
        return 0
    fi
    days=$(((exp - now) / 86400))
    if [ "$days" -lt "$EXPIRY_WARN_DAYS" ]; then
        warn "RUNNER_STATUS_TOKEN expires soon" "The token expires on $raw (in $days days); after that the CI jobs move to the cloud. $RENEW"
    fi
}

main() {
    eligible || return 0
    if [ -z "${RUNNER_STATUS_TOKEN:-}" ]; then
        echo "RUNNER_STATUS_TOKEN is not set — cloud"
        return 0
    fi
    if ! STATE=$(mktemp -d "${TMPDIR:-/tmp}/ci-pick-runner.XXXXXX" 2>/dev/null); then
        STATE=""
        echo "no temporary directory — the runner and token warnings are off"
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
    if [ -n "$STATE" ]; then
        warn_listing
        warn_expiry
    fi
}

main
write
exit 0
