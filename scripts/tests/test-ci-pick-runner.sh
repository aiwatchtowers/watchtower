#!/bin/bash
# Tests for scripts/ci-pick-runner.sh (the CI `gate` job's runner picker).
#
# `gh` is a stub first in PATH; it logs the path and the token it was given
# and prints, by path: the repository runner list STUB_RUNNERS (page 2:
# STUB_RUNNERS_P2), the organization's runner group list STUB_GROUPS (page
# 2: STUB_GROUPS_P2), group 1's runners STUB_ORG_RUNNERS, group 2's
# STUB_ORG_RUNNERS2, group 1's repositories STUB_GROUP_REPOS, the repository
# STUB_REPO (any of them FAIL → exits 1 with no output, HTTP<status> → exits
# 1 printing that status's headers and a body as `gh api -i` does, HANG → sleeps past PICK_TIMEOUT, NOBODY → succeeds printing headers
# and no body). Every answer starts with response headers, plus the token
# expiry header when STUB_EXPIRY is set.
# The fixtures carry only the fields GitHub's REST reference documents for
# these responses ("List self-hosted runners …", "List self-hosted runner
# groups for an organization", "List repository access to a self-hosted
# runner group"). Unless a case says otherwise the group list fails (a
# token without the organization permission, or a repository owned by a
# user), and REPO_VISIBILITY is "public".
#
# Covers:
#   - push / workflow_dispatch / same-repo PR with both labels online → Mac
#   - fork PR, PR with no head repo, another event → cloud, no gh call
#   - no token                                   → cloud, no gh call
#   - gh fails, hangs, prints junk or JSON without a runner list, a list
#     whose runners lack their labels → cloud
#   - no runner online, only offline runners    → cloud
#   - only wt-swift / only wt-general online    → that class alone on the Mac
#   - organization runners, read group by group: online in an admitted
#     group only → Mac; the group list fails but the repo list shows the
#     runner → Mac; both fail, both junk, junk + failure, junk next to an
#     offline list → cloud; a group's runner list failing or junk leaves that
#     group out; labels union across the lists and across two groups; the
#     org is GITHUB_REPOSITORY's owner
#   - runner groups: visibility all/selected/private/unknown/missing against
#     a public, private or internal repository; allows_public_repositories
#     true/false/missing; the repository listed or not in a selected group;
#     restricted_to_workflows true/missing/null; a group without an id → the
#     group's runners are read only when it admits the repository; a denied
#     group leaves the repository's own runners counting; the visibility read
#     from the API when REPO_VISIBILITY is empty, unknown → org left out
#   - one deadline for all calls: a hanging first call leaves no time for the
#     next, which is never made; a second page of the repository list and of
#     the group list is read; a later page that fails, is HTML, empty,
#     blank or no list object fails the whole listing → cloud
#   - the run's summary page: a `::warning` when a list call failed and a
#     class fell back to the cloud (every kind of list call; the status, the
#     remedy and the classes it names; the first failure wins), and when the
#     token's expiry header (UTC or a numeric offset) is near or past; none
#     for the other fallbacks or a failure that cost no class its Mac; no
#     warnings and the same decision without a temporary directory; the token
#     never printed
#   - a large answer is read without a "Broken pipe"
#   - the token reaches gh as GH_TOKEN; the script always exits 0
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PICK="$SCRIPT_DIR/../ci-pick-runner.sh"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

if ! bash -n "$PICK"; then
    echo "FAIL: ci-pick-runner.sh does not parse"
    exit 1
fi
if ! command -v jq >/dev/null; then
    echo "FAIL: jq is required by ci-pick-runner.sh"
    exit 1
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/ci-pick-runner-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
cat > "$TMP/bin/gh" <<'EOF'
#!/bin/bash
echo "gh $* token=$GH_TOKEN" >> "$STUB_LOG"
[ "$1" = api ] && [ "$2" = -i ] || exit 2
case "$3" in
repos/acme/repo/actions/runners\?*page=2) body=${STUB_RUNNERS_P2:-'{"runners":[]}'} ;;
repos/acme/repo/actions/runners\?*) body=$STUB_RUNNERS ;;
orgs/acme/actions/runner-groups\?*page=2) body=${STUB_GROUPS_P2:-'{"total_count":0,"runner_groups":[]}'} ;;
orgs/acme/actions/runner-groups\?*) body=$STUB_GROUPS ;;
orgs/acme/actions/runner-groups/1/runners\?*) body=$STUB_ORG_RUNNERS ;;
orgs/acme/actions/runner-groups/2/runners\?*) body=$STUB_ORG_RUNNERS2 ;;
orgs/acme/actions/runner-groups/1/repositories\?*) body=$STUB_GROUP_REPOS ;;
repos/acme/repo) body=$STUB_REPO ;;
*) exit 2 ;;
esac
headers() { # status line
    printf 'HTTP/2.0 %s\r\nContent-Type: application/json; charset=utf-8\r\n' "$1"
    [ -z "${STUB_EXPIRY:-}" ] || printf 'Github-Authentication-Token-Expiration: %s\r\n' "$STUB_EXPIRY"
    printf '\r\n'
}
case "$body" in
FAIL) exit 1 ;;
HANG) exec sleep 5 ;;
HTTP[0-9]*) headers "${body#HTTP} Some Reason"; echo '{"message":"no"}'; echo "gh: no (HTTP ${body#HTTP})" >&2; exit 1 ;;
NOBODY) headers "200 OK" ;;
*) headers "200 OK"; echo "$body" ;;
esac
EOF
chmod +x "$TMP/bin/gh"
# A `timeout` for hosts without coreutils' (stock macOS), so HANG is covered
# everywhere; the script uses whichever is on PATH. Like the real one it exits
# 124 at its deadline. The watcher keeps no hold on stdout, or the caller's
# $(...) would wait for its sleep.
if ! command -v timeout >/dev/null; then
    cat > "$TMP/bin/timeout" <<'EOF'
#!/bin/bash
secs=$1; shift
"$@" & child=$!
( sleep "$secs" & nap=$!; trap 'kill "$nap"; exit' TERM; wait "$nap"; kill "$child" ) >/dev/null 2>&1 & watcher=$!
wait "$child" 2>/dev/null; rc=$?
kill "$watcher" 2>/dev/null
[ "$rc" -ne 143 ] || rc=124 # only the watcher sends TERM
exit "$rc"
EOF
    chmod +x "$TMP/bin/timeout"
fi

LINUX_CLOUD='"ubuntu-24.04"'
MACOS_CLOUD='"macos-26"'
GENERAL='["self-hosted","wt-general"]'
SWIFT='["self-hosted","wt-swift"]'

runner() { # name status label...
    local name=$1 status=$2 labels="" l
    shift 2
    local id=0 type
    for l in self-hosted macOS ARM64 "$@"; do
        id=$((id + 1))
        type=read-only
        case "$l" in wt-*) type=custom ;; esac
        labels="$labels${labels:+,}{\"id\":$id,\"name\":\"$l\",\"type\":\"$type\"}"
    done
    printf '{"id":7,"name":"%s","os":"macOS","status":"%s","busy":false,"labels":[%s],"ephemeral":false,"version":"2.338.2"}' \
        "$name" "$status" "$labels"
}
list() {
    local IFS=,
    printf '{"total_count":%d,"runners":[%s]}' "$#" "$*"
}

BOTH=$(list "$(runner swift online wt-swift)" "$(runner general-1 online wt-general)" "$(runner general-2 offline wt-general)")
SWIFT_ONLY=$(list "$(runner swift online wt-swift)" "$(runner general-1 offline wt-general)")
GENERAL_ONLY=$(list "$(runner swift offline wt-swift)" "$(runner general-3 online wt-general)")
ALL_OFFLINE=$(list "$(runner swift offline wt-swift)" "$(runner general-1 offline wt-general)")
OTHER_LABEL=$(list "$(runner elsewhere online some-other-label)")
EMPTY=$(list)
NO_LABELS='{"total_count":1,"runners":[{"id":7,"name":"x","os":"macOS","status":"online","busy":false}]}'
HUNDRED_OFFLINE=$(for i in $(seq 1 100); do runner "general-$i" offline wt-general; echo; done | paste -sd, -)
HUNDRED_OFFLINE="{\"total_count\":101,\"runners\":[$HUNDRED_OFFLINE]}"

# group <id> <visibility> <allows_public> <restricted>: one runner group as
# GET /orgs/{org}/actions/runner-groups lists it; "-" leaves a field out.
group() {
    local vis=\"$2\" pub=$3 res=$4 out
    out="{\"id\":$1,\"name\":\"group-$1\",\"default\":false,\"runners_url\":\"https://api.github.com/orgs/acme/actions/runner-groups/$1/runners\",\"inherited\":false"
    [ "$2" = - ] || out="$out,\"visibility\":$vis"
    [ "$pub" = - ] || out="$out,\"allows_public_repositories\":$pub"
    [ "$res" = - ] || out="$out,\"restricted_to_workflows\":$res,\"selected_workflows\":[]"
    printf '%s,"workflow_restrictions_read_only":false}' "$out"
}
groups() { # group...
    local IFS=,
    printf '{"total_count":%d,"runner_groups":[%s]}' "$#" "$*"
}
GROUPS_ALL=$(groups "$(group 1 all true false)")

# pick <label> <event> <head repo> <token> <runners> <want linux> <want macos> <want swift> <want gh calls> [<want log text>]
# The organization's runner groups are ORG_GROUPS (FAIL unless set for the
# call; page 2 GROUPS_P2), group 1's runners ORG_RUNNERS, group 2's
# ORG_RUNNERS2, group 1's repositories GROUP_REPOS, the repository
# REPO_JSON, the event's visibility VIS, page 2 of the repository list
# RUNNERS_P2. ORG_READ=0: the group list is not expected to be read.
# Warnings: WARN is the text the one expected `::warning` line holds (WARN2:
# a second line's, then exactly two are expected), "none" for no warning, or
# "auto": one listing warning if the log shows a failed list call and the case
# wants a class in the cloud, none otherwise. NOT_IN_LOG must not appear.
ORG_GROUPS=FAIL
GROUPS_P2=""
ORG_RUNNERS=$EMPTY
ORG_RUNNERS2=$EMPTY
GROUP_REPOS='{"total_count":0,"repositories":[]}'
REPO_JSON='{"visibility":"public"}'
VIS=public
RUNNERS_P2=""
ORG_READ=1
EXPIRY=""
LISTING="Runner picker could not list all runners"
WARN=auto
WARN2=""
NOT_IN_LOG=""
PICK_TMPDIR=$TMP
LEAK=ghp_SECRET_VALUE_9
PICK_NOW=1797681600 # 2026-12-19 12:00:00 UTC
pick() {
    local label=$1 out="$TMP/out" log="$TMP/log" stdout rc=0
    : > "$out"
    : > "$log"
    # SIGPIPE ignored, as under a CI runner: a write to a closed pipe is then
    # reported ("Broken pipe") instead of ending the writer silently.
    stdout=$(trap '' PIPE; EVENT=$2 HEAD_REPO=$3 RUNNER_STATUS_TOKEN=$4 STUB_RUNNERS=$5 STUB_ORG_RUNNERS=$ORG_RUNNERS STUB_LOG=$log STUB_EXPIRY=$EXPIRY PICK_NOW=$PICK_NOW \
        STUB_GROUPS=$ORG_GROUPS STUB_GROUPS_P2=$GROUPS_P2 STUB_ORG_RUNNERS2=$ORG_RUNNERS2 STUB_GROUP_REPOS=$GROUP_REPOS STUB_REPO=$REPO_JSON STUB_RUNNERS_P2=$RUNNERS_P2 \
        REPO_VISIBILITY=$VIS GITHUB_OUTPUT=$out GITHUB_REPOSITORY=acme/repo PICK_TIMEOUT=2 TMPDIR=$PICK_TMPDIR \
        PATH="$TMP/bin:$PATH" "$BASH" "$PICK" 2>&1) || rc=$?
    local want got calls warnings warns wantwarn=$WARN wantwarns=1
    if [ "$wantwarn" = auto ]; then
        wantwarn=none
        if [[ "$6$8" == *ubuntu* || "$6$8" == *macos* ]] &&
            grep -qE '^listing the .* failed$|^the list of .* did not parse$' <<< "$stdout"; then
            wantwarn=$LISTING
        fi
    fi
    [ "$wantwarn" != none ] || { wantwarn=""; wantwarns=0; }
    [ -z "$WARN2" ] || wantwarns=2
    warnings=$(grep '^::warning title=' <<< "$stdout" || true)
    warns=$(grep -c . <<< "$warnings" || true)
    want=$(printf 'linux=%s\nmacos=%s\nswifttest=%s' "$6" "$7" "$8")
    got=$(cat "$out")
    calls=$(grep -c '^gh ' "$log" || true)
    if [ "$rc" -ne 0 ]; then
        note_fail "$label: exit $rc ($stdout)"
    elif [ "$got" != "$want" ]; then
        note_fail "$label: wrote '$got', want '$want' ($stdout)"
    elif [ "$calls" -ne "$9" ]; then
        note_fail "$label: $calls gh calls, want $9"
    elif [ "$calls" -gt 0 ] && ! grep -q "token=$4\$" "$log"; then
        note_fail "$label: gh did not get the token as GH_TOKEN ($(cat "$log"))"
    elif [ "$calls" -gt 0 ] && [ "$ORG_READ" -eq 1 ] && ! grep -q '^gh api -i orgs/acme/actions/runner-groups?' "$log"; then
        note_fail "$label: the organization's runner groups were not read from orgs/acme ($(cat "$log"))"
    elif [ "$warns" -ne "$wantwarns" ]; then
        note_fail "$label: $warns warnings, want $wantwarns ($stdout)"
    elif [[ "$warnings" != *"$wantwarn"* || "$warnings" != *"$WARN2"* ]]; then
        note_fail "$label: no warning with '$wantwarn'${WARN2:+ and '$WARN2'} ($stdout)"
    elif [ -n "$NOT_IN_LOG" ] && [[ "$stdout" == *"$NOT_IN_LOG"* ]]; then
        note_fail "$label: the log holds '$NOT_IN_LOG' ($stdout)"
    elif [[ "$stdout" == *"Broken pipe"* ]]; then
        note_fail "$label: broken pipe ($stdout)"
    elif [ "${#4}" -gt 8 ] && [[ "$stdout" == *"$4"* ]]; then
        note_fail "$label: the token was printed"
    elif [ -n "${10:-}" ] && [[ "$stdout" != *"${10}"* ]]; then
        note_fail "$label: log '$stdout' lacks '${10}'"
    else
        echo "ok: $label — ${stdout//$'\n'/ | }"
    fi
}

pick "push, both online" push "" tok "$BOTH" "$GENERAL" "$GENERAL" "$SWIFT" 2
pick "workflow_dispatch, both online" workflow_dispatch "" tok "$BOTH" "$GENERAL" "$GENERAL" "$SWIFT" 2
pick "same-repo PR, both online" pull_request acme/repo tok "$BOTH" "$GENERAL" "$GENERAL" "$SWIFT" 2
pick "fork PR" pull_request someone/repo tok "$BOTH" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 0 "someone/repo"
pick "PR without a head repo" pull_request "" tok "$BOTH" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 0 "unknown repository"
pick "another event" schedule "" tok "$BOTH" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 0 "event schedule"
pick "no token" push "" "" "$BOTH" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 0 "not set"
pick "gh fails" push "" tok FAIL "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "no runner list could be read"
ORG_READ=0
pick "gh hangs: no time left for the org list" push "" tok HANG "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 1 "no runner list could be read"
ORG_READ=1
pick "junk output" push "" tok "<html>rate limited</html>" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "list of repository runners did not parse"
pick "JSON without a runner list" push "" tok '{"message":"Bad credentials"}' "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "list of repository runners did not parse"
pick "no runners" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "no runner online"
pick "all offline" push "" tok "$ALL_OFFLINE" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "no runner online"
pick "another label online" push "" tok "$OTHER_LABEL" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2
pick "only wt-swift online" push "" tok "$SWIFT_ONLY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$SWIFT" 2
pick "only wt-general online" push "" tok "$GENERAL_ONLY" "$GENERAL" "$GENERAL" "$MACOS_CLOUD" 2

pick "runners without labels" push "" tok "$NO_LABELS" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "list of repository runners did not parse"

# Organization-level runners (setup-mac-runner.sh --org), group by group.
ORG_GROUPS=$GROUPS_ALL
ORG_RUNNERS=$BOTH
pick "org group online, repo list empty" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 3
pick "org group online, repo list fails" push "" tok FAIL "$GENERAL" "$GENERAL" "$SWIFT" 3 "listing the repository runners failed"
pick "org group online, repo list junk" push "" tok "<html>oops</html>" "$GENERAL" "$GENERAL" "$SWIFT" 3 "list of repository runners did not parse"
pick "org group online, fork PR" pull_request someone/repo tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 0
ORG_RUNNERS=$NO_LABELS
pick "org group runners without labels" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "list of runners of organization runner group 1 did not parse"
pick "org group runners without labels, repo online" push "" tok "$GENERAL_ONLY" "$GENERAL" "$GENERAL" "$MACOS_CLOUD" 3
ORG_RUNNERS=$SWIFT_ONLY
pick "union: wt-swift in org, wt-general in repo" push "" tok "$GENERAL_ONLY" "$GENERAL" "$GENERAL" "$SWIFT" 3
ORG_RUNNERS=FAIL
pick "group runner list fails, repo online" push "" tok "$BOTH" "$GENERAL" "$GENERAL" "$SWIFT" 3 "listing the runners of organization runner group 1 failed"
pick "group runner list fails, repo empty" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "no runner online"
ORG_RUNNERS='{"total_count":1,"runners":"nope"}'
pick "group runners not an array" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "list of runners of organization runner group 1 did not parse"
ORG_RUNNERS=$BOTH
ORG_GROUPS=FAIL
pick "group list fails, repo list online" push "" tok "$BOTH" "$GENERAL" "$GENERAL" "$SWIFT" 2 "listing the organization runner groups failed"
ORG_GROUPS=HANG
pick "group list hangs, repo list fails" push "" tok FAIL "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "no runner list could be read"
ORG_GROUPS="<html>rate limited</html>"
pick "group list junk, repo fails" push "" tok FAIL "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "list of organization runner groups did not parse"
pick "group list junk, repo junk" push "" tok '{"message":"Bad credentials"}' "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "no runner list could be read"
pick "group list junk, repo all offline" push "" tok "$ALL_OFFLINE" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "no runner online"
ORG_GROUPS='{"total_count":1,"runner_groups":"nope"}'
pick "groups not an array, repo empty" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "list of organization runner groups did not parse"
ORG_GROUPS=$(groups)
pick "no runner groups, repo empty" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "no runner online"
ORG_GROUPS=$GROUPS_ALL
ORG_RUNNERS=$ALL_OFFLINE
pick "both lists all offline" push "" tok "$ALL_OFFLINE" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "no runner online"
ORG_RUNNERS=$BOTH

# Runner groups: does the group admit acme/repo? A denied group's runners
# are never listed.
ORG_GROUPS=$(groups "$(group 1 selected true false)")
GROUP_REPOS='{"total_count":2,"repositories":[{"id":1,"name":"other","full_name":"acme/other","private":false},{"id":2,"name":"Repo","full_name":"Acme/Repo","private":false}]}'
pick "selected group lists the repository" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 4
GROUP_REPOS='{"total_count":1,"repositories":[{"id":1,"name":"other","full_name":"acme/other","private":false}]}'
pick "selected group without the repository" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "does not admit acme/repo"
pick "denied group, repo-level runners still count" push "" tok "$GENERAL_ONLY" "$GENERAL" "$GENERAL" "$MACOS_CLOUD" 3
GROUP_REPOS=FAIL
pick "selected group, repository list fails" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "could not be checked"
GROUP_REPOS='{"total_count":1,"repositories":"nope"}'
pick "selected group, repository list junk" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "could not be checked"
ORG_GROUPS=$(groups "$(group 1 all false false)")
pick "group closed to public repos, public repo" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
VIS=private
pick "group closed to public repos, private repo" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 3
ORG_GROUPS=$(groups "$(group 1 all - false)")
pick "allows_public missing, private repo" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 3
VIS=public
pick "allows_public missing, public repo" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 all null false)")
pick "allows_public null, public repo" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 private false false)")
VIS=internal
pick "private-only group, internal repo" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 3
VIS=public
ORG_GROUPS=$(groups "$(group 1 private true false)")
pick "private-only group, public repo" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 everyone true false)")
pick "unknown group visibility" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 - true false)")
pick "group without a visibility" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 all true true)")
pick "group restricted to selected workflows" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 all true -)")
pick "restricted_to_workflows missing" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 all true null)")
pick "restricted_to_workflows null" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group 1 all true '"false"')")
pick "restricted_to_workflows a string" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "does not admit"
ORG_GROUPS=$(groups "$(group null all true false)")
pick "group without an id" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "group (none)"
ORG_GROUPS=$(groups "$(group 1 all true true)" "$(group 2 all true false)")
ORG_RUNNERS2=$SWIFT_ONLY
pick "two groups: restricted one left out, the other counts" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$SWIFT" 3 "group 1 does not admit"
ORG_GROUPS=$(groups "$(group 1 all true false)" "$(group 2 all true false)")
ORG_RUNNERS=$GENERAL_ONLY
pick "two groups: labels union" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 4
ORG_RUNNERS=$BOTH
ORG_RUNNERS2=$EMPTY
ORG_GROUPS=$(groups "$(group 1 all false false)")
VIS=""
REPO_JSON='{"visibility":"private"}'
pick "visibility from the API: private" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 4
REPO_JSON='{"visibility":"public"}'
pick "visibility from the API: public" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "does not admit"
REPO_JSON=FAIL
pick "visibility unknown" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "visibility is unknown"
VIS=public
ORG_GROUPS=$GROUPS_ALL

# One deadline for all calls: the repository list hangs, so the group list
# (with online runners) is never asked for.
ORG_READ=0
pick "repo list hangs, group list never read" push "" tok HANG "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 1 "listing the organization runner groups failed"
ORG_READ=1
# A full first page of the repository list: the second is read too.
ORG_GROUPS=FAIL
RUNNERS_P2=$SWIFT_ONLY
pick "repo list page 2" push "" tok "$HUNDRED_OFFLINE" "$LINUX_CLOUD" "$MACOS_CLOUD" "$SWIFT" 3
RUNNERS_P2=""
# A full first page of the group list (100 groups closed to public
# repositories): the admitted group 1 on page 2 is read.
HUNDRED_GROUPS=$(for i in $(seq 2 101); do group "$i" all false false; echo; done | paste -sd, -)
ORG_GROUPS="{\"total_count\":101,\"runner_groups\":[$HUNDRED_GROUPS]}"
GROUPS_P2=$GROUPS_ALL
pick "group list page 2" push "" tok "$EMPTY" "$GENERAL" "$GENERAL" "$SWIFT" 4
GROUPS_P2=""
ORG_GROUPS=FAIL

# A later page that is no valid list fails the whole listing: the labels of
# the pages before it do not count (a part-read list is no list).
HUNDRED_ONLINE=$(for i in $(seq 1 100); do runner "general-$i" online wt-general; echo; done | paste -sd, -)
HUNDRED_ONLINE="{\"total_count\":101,\"runners\":[$HUNDRED_ONLINE]}"
for bad in FAIL "<html>oops</html>" NOBODY "   " '[]' '{"runners":"x"}' '{"runners":[]} {"runners":[]}'; do
    RUNNERS_P2=$bad
    pick "repo list page 2 is '$bad'" push "" tok "$HUNDRED_ONLINE" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3
done
RUNNERS_P2=""
ORG_RUNNERS=$BOTH
for bad in FAIL "<html>oops</html>" NOBODY "   " '[]' '{"runner_groups":"x"}' '{"runner_groups":[]} {"runner_groups":[]}'; do
    ORG_GROUPS="{\"total_count\":101,\"runner_groups\":[$(group 1 all true false)$(for i in $(seq 2 100); do echo ,"$(group "$i" all false false)"; done | tr -d '\n')]}"
    GROUPS_P2=$bad
    pick "group list page 2 is '$bad'" push "" tok "$EMPTY" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3
done
GROUPS_P2=""
ORG_GROUPS=FAIL

# The run's summary page: a failed listing and the token's expiry.
# warn_case <label> <runners> <org groups> <want linux> <want macos> <want swift> [<want gh calls> [<want log text>]]
warn_case() {
    ORG_GROUPS=$3
    pick "$1" push "" "$LEAK" "$2" "$4" "$5" "$6" "${7:-2}" "${8:-}"
}
NEITHER="No online runner labelled wt-general or wt-swift is in the lists that were read, so their jobs run in the cloud."
RENEW="Renew the secret RUNNER_STATUS_TOKEN (scripts/ci-runner/README.md, section Renewing RUNNER_STATUS_TOKEN)."
REPEATS="Check RUNNER_STATUS_TOKEN only if this repeats"
ORG_RUNNERS=$BOTH
for st in 401 403 404; do
    WARN="HTTP $st"
    warn_case "both lists answer $st" HTTP$st HTTP$st "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "$NEITHER $RENEW"
done
WARN="expired or revoked"
warn_case "401 says expired" HTTP401 FAIL "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD"
WARN="HTTP 404"
warn_case "first failure names the status" HTTP404 HTTP401 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD"
# The documented setup: the repository's own list is readable and empty, the
# runners are the organization's.
WARN="HTTP 403"
warn_case "repo list empty, group list 403" "$EMPTY" HTTP403 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "$NEITHER $RENEW"
warn_case "repo list offline, group list 403" "$ALL_OFFLINE" HTTP403 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD"
ORG_RUNNERS=HTTP403
warn_case "repo list empty, group runners 403" "$EMPTY" "$GROUPS_ALL" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "$NEITHER"
GROUP_REPOS=HTTP403
warn_case "repo list empty, group repositories 403" "$EMPTY" "$(groups "$(group 1 selected true false)")" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "$NEITHER"
WARN="HTTP 404"
warn_case "repo list fails, group runners fail" HTTP404 "$GROUPS_ALL" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3 "$NEITHER"
ORG_RUNNERS=$BOTH
WARN="no answer"
warn_case "repo list empty, group list times out" "$EMPTY" HANG "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "$REPEATS"
ORG_READ=0
warn_case "timeout" HANG HANG "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 1 "$REPEATS"
ORG_READ=1
# One class on the Mac, the other lost to the failed call: only that one is
# named.
WARN="HTTP 403"
NOT_IN_LOG="labelled wt-general or"
warn_case "wt-swift found, group list 403" "$SWIFT_ONLY" HTTP403 "$LINUX_CLOUD" "$MACOS_CLOUD" "$SWIFT" 2 "No online runner labelled wt-general is in the lists that were read, so its jobs run in the cloud."
warn_case "wt-general found, group list 403" "$GENERAL_ONLY" HTTP403 "$GENERAL" "$GENERAL" "$MACOS_CLOUD" 2 "No online runner labelled wt-swift is in the lists that were read, so its jobs run in the cloud."
# Not the token's fault: no call to renew it.
NOT_IN_LOG="Renew the secret"
WARN="HTTP 503"
warn_case "both lists answer 503" HTTP503 HTTP503 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "$REPEATS"
WARN="no usable answer"
warn_case "no answer at all" FAIL FAIL "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "$REPEATS"
warn_case "200 with junk on both lists" "<html>x</html>" "<html>x</html>" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "$REPEATS"
NOT_IN_LOG="HTTP 403"
warn_case "junk first, then 403" "<html>x</html>" HTTP403 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD"
NOT_IN_LOG=""
# Silent: both classes on the Mac despite a failed call, every list read and
# the Mac offline, no token, a fork.
WARN=none
warn_case "repo list 401, org list read" HTTP401 "$GROUPS_ALL" "$GENERAL" "$GENERAL" "$SWIFT" 3
warn_case "org list 403, repo list read" "$BOTH" HTTP403 "$GENERAL" "$GENERAL" "$SWIFT"
ORG_RUNNERS=$ALL_OFFLINE
warn_case "all lists read, all runners offline" "$ALL_OFFLINE" "$GROUPS_ALL" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 3
ORG_RUNNERS=$BOTH
pick "no token, no warning" push "" "" HTTP401 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 0
pick "fork PR, no warning" pull_request someone/repo "$LEAK" HTTP401 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 0
# No temporary directory: no warnings, one log line, the same decision.
PICK_TMPDIR=$TMP/missing
EXPIRY="2026-12-20 00:00:00 UTC"
warn_case "no temporary directory, lists fail" HTTP401 HTTP401 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD" 2 "warnings are off"
warn_case "no temporary directory, both online" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT" 2 "warnings are off"
PICK_TMPDIR=$TMP
EXPIRY=""
# An answer larger than a pipe's buffer (and under Linux's 128 KB limit for
# one environment string).
LARGE="${BOTH%\}},\"pad\":\"$(printf '%0110000d' 0)\"}"
warn_case "large answer" "$LARGE" FAIL "$GENERAL" "$GENERAL" "$SWIFT"

# Token expiry (now is 2026-12-19 12:00:00 UTC).
WARN="expires soon"
EXPIRY="2026-12-30 12:00:00 UTC"
warn_case "expiry in 11 days" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT" 2 "in 11 days"
EXPIRY="2027-01-01 12:00:00 UTC"
warn_case "expiry in 13 days" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT" 2 "in 13 days"
EXPIRY="2026-12-20 00:00:00 UTC"
warn_case "expiry in 12 hours" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT" 2 "in 0 days"
# 14 days is 2027-01-02 12:00 UTC: each is inside only with its offset
# subtracted.
for near in "2027-01-02 13:00:00 +0200" "2026-12-19 11:00:00 -0130"; do
    EXPIRY=$near
    warn_case "expiry near with an offset ($near)" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT" 2 "expires on $near"
done
EXPIRY="2026-12-30 12:00:00 UTC"
warn_case "expiry soon, nobody online" "$ALL_OFFLINE" "$(groups)" "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD"
WARN="has expired"
for past in "2026-12-10 00:00:00 UTC" "2026-12-19 13:00:00 +0200"; do
    EXPIRY=$past
    warn_case "expired ($past)" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT"
done
WARN=none
for far in "2027-01-02 11:00:00 -0200" "2027-01-02 14:00:00 +0200" "2027-01-02 12:00:00 UTC" "2027-03-01 00:00:00 UTC" "2028-02-29 23:59:59 UTC"; do
    EXPIRY=$far
    warn_case "expiry far ($far)" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT"
done
EXPIRY=""
warn_case "no expiry header" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT"
for bad in "next tuesday" "2026-13-40 99:99:99 UTC" "2026-12-30" "2026-12-30 12:00:00" "Dec 30 2026" "2026-12-30 12:00:00 CEST" "2026-12-30 12:00:00 +02:00" "2026-12-30 12:00:00 +0260"; do
    EXPIRY=$bad
    warn_case "malformed expiry ($bad)" "$BOTH" FAIL "$GENERAL" "$GENERAL" "$SWIFT" 2 "could not be read"
done
# A failed listing and a near expiry together: two warnings.
EXPIRY="2026-12-30 12:00:00 UTC"
WARN="title=$LISTING::"
WARN2="title=RUNNER_STATUS_TOKEN expires soon::"
warn_case "401 with the expiry header" HTTP401 HTTP401 "$LINUX_CLOUD" "$MACOS_CLOUD" "$MACOS_CLOUD"

if [ "$FAILURES" -gt 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "all ci-pick-runner tests passed"
