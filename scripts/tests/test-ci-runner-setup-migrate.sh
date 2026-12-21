#!/bin/bash
# Tests for scripts/ci-runner/setup-mac-runner.sh's registration logic: where
# each runner folder is registered, what a run does with it, the checks
# before anything changes, and the moves. The script is sourced with
# SETUP_MAC_RUNNER_LIB=1 (functions only) inside a subshell per case, with
# stubs first in PATH:
#   sudo       drops its options and runs the command as you; refuses (exit
#              98, logged BLOCKED) any absolute path outside this test's
#              temp folder, so nothing on the machine can change
#   gh         `api -X POST <path> --jq .token` prints tok:<path>, or fails
#              when <path> is in STUB_GH_DENY; `api -X PUT` (the fork PR
#              approval) logs only; the runner group listing prints
#              STUB_GROUPS (FAIL → exits 1); `…/actions/runners?name=N` (the
#              busy check) answers as GitHub's "List self-hosted runners"
#              does: one runner N, id STUB_ID (default 1), busy when in
#              STUB_BUSY; no such runner (a complete
#              empty list) when in STUB_UNKNOWN, a failed call when in
#              STUB_BUSY_FAIL, HTML when in STUB_JUNK, a full page of other
#              runners (total_count 100, so the list itself is
#              complete) when in STUB_FULLPAGE, a total_count that does not match
#              the list when in STUB_BADCOUNT, a row without a name when in
#              STUB_BADROW, two concatenated objects when in STUB_TWOOBJ;
#              `…/actions/runners?per_page=1` (the org access check) succeeds
#   launchctl  logs only
#   config.sh  (in each runner folder and the runner tarball) logs its
#              arguments and token; `remove` deletes .runner (fails with
#              STUB_REMOVE_FAIL=1), a registration writes .runner with --url
#              (fails with STUB_REG_FAIL=1)
# configure_runner and remove_trim_daemon are replaced by loggers; for
# install(), the slow or machine-wide steps (ensure_user, ensure_tools,
# download_runner, install_trim_daemon, the home check) are loggers too.
#
# Covers:
#   - registered_target: organization and repository URLs, a trailing slash,
#     CRLF line ends, a UTF-8 BOM, no .runner, a non-github.com URL, a path
#     with too many parts or a bad character → empty
#   - runner_token: orgs/… for an organization, repos/… for OWNER/NAME
#   - same target in another letter case → kept, nothing registered
#   - no --org/--repo: the runners' current target is kept (no implicit
#     move); an explicit other target without --move → left there; runners
#     split across two targets → refused
#   - --move: one runner at a time (unregister with the old target's token,
#     register with the new one's), .runner rewritten; a folder INSTANCES no
#     longer lists is unregistered with its own target's token and deleted
#   - preflight failures (an old target's remove token, the destination's
#     registration token, a missing runner group) → exit 1, nothing touched;
#     the same for --uninstall
#   - unregistering fails → the local registration is dropped, the runner is
#     named for removal by hand (and in the final or EXIT summary as still
#     registered at its old target), and it is registered at the new target
#   - a .runner with no github.com URL → left as it is, even with --move
#   - --move skips a runner that is busy at its old target, or whose state
#     cannot be read (failed call, junk, a full page without it): it stays
#     registered there and the final summary names it; a runner GitHub lists
#     nowhere (a complete list without it) is a stale registration: only its
#     local registration is dropped (no remove call) and the folder is
#     registered to the new target; an answer that is not a complete list
#     (total_count off, a row without a name, two objects) is unreadable: skipped
#   - the busy check asks for the registration its .runner records (agentName,
#     agentId), not the folder's name: a listed runner of that name with the
#     id is moved (removed remotely), one of the name with another id is left,
#     none of the name is a stale registration
#   - the summaries (the EXIT note, install's, uninstall's) give each runner
#     touched one line with its last state: interrupted while unregistering,
#     unregistered not registered again, still listed at the old target,
#     unregistered with its folder not deleted, removed, moved, left; "no
#     runner was unregistered or registered" only when none changed
#   - a new folder would register elsewhere than runners left in place
#     (--org without --move) → refused before anything changes
#   - a failure while the runners change → the runner left unregistered is
#     named with how to restore; running again registers it
#   - the fork PR approval goes to the target repository (given or read off
#     the runners), --repo for an organization, the default repository for
#     its own organization; another organization without --repo → refused
#   - install() on a first install (no ci home): the registration token and the
#     runner group are checked before the policy, ensure_user and ensure_tools
#   - install(): the early checks (plan, tokens, approval policy) come before
#     ensure_user/ensure_tools/download, the tokens are got again after them
#     and before the first runner change; each refusal (split, organization
#     without --repo, a token refused) stops before anything is installed
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SETUP="$SCRIPT_DIR/../ci-runner/setup-mac-runner.sh"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

TMP="$(mktemp -d "${TMPDIR:-/tmp}/ci-runner-migrate-test.XXXXXX")"
TMP="$(cd "$TMP" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin" "$TMP/pkg"
export STUB_ROOT="$TMP" STUB_LOG="$TMP/log"

cat > "$TMP/bin/sudo" <<'EOF'
#!/bin/bash
while [ $# -gt 0 ]; do
    case "$1" in
    -u) shift 2 ;;
    -H | -v | --preserve-env=*) shift ;;
    *) break ;;
    esac
done
[ $# -gt 0 ] || exit 0
for a in "$@"; do
    case "$a" in
    "$STUB_ROOT"/* | /bin/bash) ;;
    /*)
        echo "BLOCKED sudo $*" >> "$STUB_LOG"
        exit 98
        ;;
    esac
done
exec "$@"
EOF
cat > "$TMP/bin/gh" <<'EOF'
#!/bin/bash
echo "gh $*" >> "$STUB_LOG"
if [ "$1 $2 $3" = "api -X POST" ]; then
    for deny in ${STUB_GH_DENY:-}; do
        [ "$4" != "$deny" ] || exit 1
    done
    echo "tok:$4"
    exit 0
fi
if [ "$1 $2 $3" = "api -X PUT" ]; then
    exit 0
fi
case "$1 $2" in
"api "*"/actions/runners?name="*)
    n=${2#*name=}
    n=${n%%&*}
    for f in ${STUB_BUSY_FAIL:-}; do [ "$n" != "$f" ] || exit 1; done
    for f in ${STUB_JUNK:-}; do
        if [ "$n" = "$f" ]; then
            echo '<html>rate limited</html>'
            exit 0
        fi
    done
    for f in ${STUB_FULLPAGE:-}; do
        if [ "$n" = "$f" ]; then
            printf '{"total_count":100,"runners":['
            for i in $(seq 1 100); do printf '{"id":%s,"name":"other-%s","busy":false},' "$i" "$i"; done | sed 's/,$//'
            echo ']}'
            exit 0
        fi
    done
    for f in ${STUB_BADCOUNT:-}; do
        if [ "$n" = "$f" ]; then
            echo '{"total_count":1,"runners":[]}'
            exit 0
        fi
    done
    for f in ${STUB_BADROW:-}; do
        if [ "$n" = "$f" ]; then
            echo '{"total_count":1,"runners":[{"id":1,"busy":false}]}'
            exit 0
        fi
    done
    for f in ${STUB_TWOOBJ:-}; do
        if [ "$n" = "$f" ]; then
            echo '{"total_count":0,"runners":[]}{"total_count":0,"runners":[]}'
            exit 0
        fi
    done
    for f in ${STUB_UNKNOWN:-}; do
        if [ "$n" = "$f" ]; then
            echo '{"total_count":0,"runners":[]}'
            exit 0
        fi
    done
    busy=false
    for f in ${STUB_BUSY:-}; do [ "$n" != "$f" ] || busy=true; done
    printf '{"total_count":1,"runners":[{"id":%s,"name":"%s","os":"macOS","status":"online","busy":%s,"labels":[{"id":1,"name":"self-hosted","type":"read-only"}]}]}\n' "${STUB_ID:-1}" "$n" "$busy"
    exit 0
    ;;
"api "*"/actions/runners?per_page=1") exit 0 ;;
esac
if [ "$1 $2" = "api --paginate" ]; then
    [ "${STUB_GROUPS:-}" != FAIL ] || exit 1
    printf '%s\n' "${STUB_GROUPS:-Default}"
    exit 0
fi
exit 2
EOF
cat > "$TMP/bin/launchctl" <<'EOF'
#!/bin/bash
echo "launchctl $*" >> "$STUB_LOG"
EOF
cat > "$TMP/pkg/config.sh" <<'EOF'
#!/bin/bash
echo "config ${PWD##*/actions-runner-} $* token=$ACTIONS_RUNNER_INPUT_TOKEN" >> "$STUB_LOG"
if [ "$1" = remove ]; then
    [ "${STUB_REMOVE_FAIL:-0}" != 1 ] || exit 1
    rm -f .runner .credentials
    exit 0
fi
[ "${STUB_REG_FAIL:-0}" != 1 ] || exit 1
url=""
while [ $# -gt 0 ]; do
    [ "$1" != --url ] || url=$2
    shift
done
printf '{\n  "agentName": "x",\n  "gitHubUrl": "%s"\n}\n' "$url" > .runner
EOF
chmod +x "$TMP/bin/"* "$TMP/pkg/config.sh"
tar czf "$TMP/runner.tar.gz" -C "$TMP/pkg" config.sh
export PATH="$TMP/bin:$PATH"

N=0
# fresh_home: a new empty ci home, in NEW_HOME (not printed: a $(…) would
# lose the counter).
NEW_HOME=""
fresh_home() {
    N=$((N + 1))
    NEW_HOME="$TMP/home-$N"
    mkdir -p "$NEW_HOME"
}
# runner_dir <home> <name> <gitHubUrl> [crlf|bom]: a registered runner folder.
runner_dir() {
    local dir="$1/actions-runner-$2" body
    mkdir -p "$dir"
    cp "$TMP/pkg/config.sh" "$dir/"
    body=$(printf '{\n  "agentName": "wt-mac-%s",\n  "gitHubUrl": "%s",\n  "poolId": 1\n}' "$2" "$3")
    case "${4:-}" in
    crlf) body=$(printf '%s\n' "$body" | awk '{ printf "%s\r\n", $0 }') ;;
    bom) body=$(printf '\357\273\277%s' "$body") ;;
    esac
    printf '%s\n' "$body" > "$dir/.runner"
}
# runner_ident <home> <name> <agentName> [agentId]: rewrites the folder's
# .runner as config.sh writes it, with another registered name (and an id).
runner_ident() {
    local dir="$1/actions-runner-$2" url
    url=$(url_of "$dir")
    {
        printf '{\n'
        [ -z "${4:-}" ] || printf '  "agentId": %s,\n' "$4"
        printf '  "agentName": "%s",\n  "poolId": 1,\n  "gitHubUrl": "%s",\n  "workFolder": "_work"\n}\n' "$3" "$url"
    } > "$dir/.runner"
}
url_of() { sed -n 's/.*"gitHubUrl": "\([^"]*\)".*/\1/p' "$1/.runner" 2>/dev/null; }

# lib: what every case sources (run inside the case's subshell).
lib() {
    # shellcheck disable=SC1090
    SETUP_MAC_RUNNER_LIB=1 source "$SETUP"
    INSTANCES="swift:wt-swift general-1:wt-general"
    configure_runner() { echo "configure $2" >> "$STUB_LOG"; }
    remove_trim_daemon() { echo "remove_trim_daemon" >> "$STUB_LOG"; }
    ci_home() { echo "$HOME_DIR"; }
    id() { echo 501; }
}

# run_case <label> <want rc> <function>: runs the function after lib in a
# child bash process under `set -e`; OUT is its output, LOG the stubs' log.
OUT="" LOG=""
run_case() {
    local label=$1 want=$2 fn=$3 rc=0
    : > "$STUB_LOG"
    # A child bash PROCESS, not a subshell: a subshell inside `$(...) || rc=$?`
    # inherits "errexit is ignored here" (POSIX; bash 3.2 and 5 alike), so a
    # failing step would not stop the function and the expected exit code would
    # not come. The child runs it as the script itself does, with -e in force
    # (sourcing the script sets it; test-build-app-guard.sh does the same).
    export -f $(declare -F | awk '{print $NF}')
    export TMP H SETUP
    OUT=$("$BASH" -c 'lib; "$1"' _ "$fn" 2>&1) || rc=$?
    LOG=$(cat "$STUB_LOG")
    if [[ "$LOG" == *BLOCKED* ]]; then
        note_fail "$label: touched a path outside the test ($LOG)"
        return 1
    fi
    if [ "$rc" -ne "$want" ]; then
        note_fail "$label: exit $rc, want $want ($OUT | $LOG)"
        return 1
    fi
}
expect() { # <label> <condition text> <test...>
    local label=$1 what=$2
    shift 2
    if "$@"; then
        echo "ok: $label — $what"
    else
        note_fail "$label: $what (out: ${OUT//$'\n'/ | }; log: ${LOG//$'\n'/ | })"
    fi
}
has() { [[ "$1" == *"$2"* ]]; }
lacks() { [[ "$1" != *"$2"* ]]; }
# once <runner>: the runner heads exactly one summary line in OUT (no indent:
# install's and uninstall's summary; two spaces: the EXIT note).
once() { [ "$(grep -cE "^( {2})?$1: " <<< "$OUT")" -eq 1 ]; }

# --- registered_target -------------------------------------------------
fresh_home; H=$NEW_HOME
runner_dir "$H" org "https://github.com/acme"
runner_dir "$H" repo "https://github.com/acme/repo"
runner_dir "$H" slash "https://github.com/acme/repo/"
runner_dir "$H" crlf "https://github.com/Acme" crlf
runner_dir "$H" bom "https://github.com/acme/repo" bom
runner_dir "$H" ghe "https://ghe.example.com/acme"
runner_dir "$H" deep "https://github.com/acme/repo/extra"
runner_dir "$H" dots "https://github.com/../x"
mkdir -p "$H/actions-runner-none"
targets() {
    local n
    for n in org repo slash crlf bom ghe deep dots none; do
        printf '%s=%s;' "$n" "$(registered_target "$H/actions-runner-$n")"
    done
}
if run_case "registered_target" 0 targets; then
    expect "registered_target" "parses org, repo, slash, CRLF, BOM; rejects the rest" \
        [ "$OUT" = "org=acme;repo=acme/repo;slash=acme/repo;crlf=Acme;bom=acme/repo;ghe=;deep=;dots=;none=;" ]
fi

fields() {
    local n
    for n in org crlf bom; do
        runner_fields "$H/actions-runner-$n"
        printf '%s=%s;' "$n" "$RF_NAME"
    done
    runner_ident "$H" org other-name 42
    runner_fields "$H/actions-runner-org"
    printf 'id=%s;name=%s;' "$RF_ID" "$RF_NAME"
    runner_fields "$H/actions-runner-repo"
    printf 'none=%s;' "$RF_ID"
    # Two objects, or a name ending in a newline: refused, both fields empty.
    for n in '{ "agentName": "x" }{ "agentName": "y" }' '{ "agentName": "x\n", "agentId": 3 }'; do
        printf '%s\n' "$n" > "$H/actions-runner-repo/.runner"
        if runner_fields "$H/actions-runner-repo"; then printf 'accepted;'; else printf 'refused[%s%s];' "$RF_NAME" "$RF_ID"; fi
    done
}
if run_case "runner_fields" 0 fields; then
    expect "runner_fields" "agentName with CRLF and BOM, a numeric agentId, a missing field, malformed files refused" \
        [ "$OUT" = "org=wt-mac-org;crlf=wt-mac-crlf;bom=wt-mac-bom;id=42;name=other-name;none=;refused[];refused[];" ]
fi

# --- runner_token routing ----------------------------------------------
tokens() {
    runner_token remove-token acme
    runner_token registration-token acme/repo
}
if run_case "runner_token" 0 tokens; then
    expect "runner_token" "orgs/ for an organization, repos/ for a repository" \
        [ "$OUT" = $'tok:orgs/acme/actions/runners/remove-token\ntok:repos/acme/repo/actions/runners/registration-token' ]
fi

# A run of the planning and the changes, as install does them.
migrate() {
    validate_args
    infer_target "$HOME_DIR"
    plan_runners "$HOME_DIR"
    preflight
    apply_runners 501 "$TMP/runner.tar.gz" /usr/bin
    say_runners "SUMMARY "
}

# --- same target, other letter case → kept -----------------------------
fresh_home; HOME_DIR=$NEW_HOME
export HOME_DIR
runner_dir "$HOME_DIR" swift "https://github.com/Acme"
runner_dir "$HOME_DIR" general-1 "https://github.com/acme/"
case_same() { ORG=acme; migrate; }
if run_case "case-insensitive target" 0 case_same; then
    expect "case-insensitive target" "nothing unregistered or registered" lacks "$LOG" "config "
    expect "case-insensitive target" "both configured" has "$LOG" $'configure swift\nconfigure general-1'
    expect "case-insensitive target" "no token asked for" lacks "$LOG" "gh "
fi

# --- no --org/--repo: stays where it is (finding 1) --------------------
case_plain() { migrate; echo "TARGET=$TARGET ORG=$ORG"; }
if run_case "no target named" 0 case_plain; then
    expect "no target named" "target inferred from the runners" has "$OUT" "TARGET=Acme ORG=Acme"
    expect "no target named" "no move back to the repository" lacks "$LOG" "config "
    expect "no target named" "runners still at the organization" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/Acme" ]
fi
case_repo_nomove() { REPO=acme/repo REPO_SET=1; migrate; }
if run_case "--repo without --move" 0 case_repo_nomove; then
    expect "--repo without --move" "runners left at the organization" lacks "$LOG" "config "
    expect "--repo without --move" "says how to move" has "$OUT" "left there (to move it to acme/repo: --move)"
    expect "--repo without --move" "still registered to the organization" \
        [ "$(url_of "$HOME_DIR/actions-runner-general-1")" = "https://github.com/acme/" ]
fi
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme"
runner_dir "$HOME_DIR" general-1 "https://github.com/acme/repo"
if run_case "split registration, no target" 1 case_plain; then
    expect "split registration, no target" "refused" has "$OUT" "registered to both acme and acme/repo"
    expect "split registration, no target" "nothing touched" lacks "$LOG" "config "
fi

# --- --move: one runner at a time --------------------------------------
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme/repo"
runner_dir "$HOME_DIR" general-1 "https://github.com/acme/repo"
runner_dir "$HOME_DIR" general-9 "https://github.com/acme/old"
mkdir -p "$HOME_DIR/actions-runner-swift/_work/keep"
case_move() { ORG=acme MOVE=1; migrate; }
if run_case "--org --move" 0 case_move; then
    configs=$(grep '^config ' <<< "$LOG" | sed 's/ --unattended.*--url \([^ ]*\).* token=/ \1 token=/')
    want="config general-9 remove token=tok:repos/acme/old/actions/runners/remove-token
config swift remove token=tok:repos/acme/repo/actions/runners/remove-token
config swift https://github.com/acme token=tok:orgs/acme/actions/runners/registration-token
config general-1 remove token=tok:repos/acme/repo/actions/runners/remove-token
config general-1 https://github.com/acme token=tok:orgs/acme/actions/runners/registration-token"
    expect "--org --move" "stray removed, then each runner unregistered and registered in turn" [ "$configs" = "$want" ]
    expect "--org --move" "tokens all asked for before the first change" \
        [ "$(grep -n '' <<< "$LOG" | grep -m1 '^[0-9]*:config' | cut -d: -f1)" -gt \
          "$(grep -n 'registration-token' <<< "$LOG" | head -1 | cut -d: -f1)" ]
    expect "--org --move" ".runner points at the organization" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme" ]
    expect "--org --move" "_work kept" [ -d "$HOME_DIR/actions-runner-swift/_work/keep" ]
    expect "--org --move" "stray folder deleted" [ ! -d "$HOME_DIR/actions-runner-general-9" ]
    expect "--org --move" "each runner in the summary with its state" eval \
        'has "$OUT" "SUMMARY wt-mac-general-9: unregistered from acme/old, folder deleted" && has "$OUT" "SUMMARY wt-mac-swift: moved from acme/repo to acme; not running until ci logs in again" && has "$OUT" "SUMMARY wt-mac-general-1: moved from acme/repo to acme"'
    expect "--org --move" "runner group not checked without --runnergroup" lacks "$LOG" "runner-groups"
fi

# --- preflight failures: nothing touched (finding 4) -------------------
untouched() { # <label>
    expect "$1" "no config.sh run, no LaunchAgent stopped" eval '[[ "$LOG" != *"config "* && "$LOG" != *launchctl* ]]'
    expect "$1" "registrations as they were" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme/repo" ]
    expect "$1" "stray folder still there" [ -d "$HOME_DIR/actions-runner-general-9" ]
}
reset_move_home() {
    fresh_home; HOME_DIR=$NEW_HOME
    runner_dir "$HOME_DIR" swift "https://github.com/acme/repo"
    runner_dir "$HOME_DIR" general-1 "https://github.com/acme/repo"
    runner_dir "$HOME_DIR" general-9 "https://github.com/acme/old"
}
reset_move_home
export STUB_GH_DENY="repos/acme/old/actions/runners/remove-token"
if run_case "old target's remove token refused" 1 case_move; then
    expect "old target's remove token refused" "says why" has "$OUT" "GitHub gave no remove-token for acme/old"
    untouched "old target's remove token refused"
fi
reset_move_home
export STUB_GH_DENY="orgs/acme/actions/runners/registration-token"
if run_case "registration token refused" 1 case_move; then
    expect "registration token refused" "names admin:org" has "$OUT" "admin:org"
    untouched "registration token refused"
fi
export STUB_GH_DENY=""
reset_move_home
case_group() { ORG=acme MOVE=1 RUNNER_GROUP=mac; migrate; }
export STUB_GROUPS=$'Default\nother'
if run_case "missing runner group" 1 case_group; then
    expect "missing runner group" "says so" has "$OUT" "acme has no runner group named mac"
    untouched "missing runner group"
fi
export STUB_GROUPS=FAIL
if run_case "runner groups unreadable" 1 case_group; then
    untouched "runner groups unreadable"
fi
export STUB_GROUPS=$'Default\nmac'
if run_case "existing runner group" 0 case_group; then
    expect "existing runner group" "registers into it" has "$LOG" "--runnergroup mac"
fi
unset STUB_GROUPS

# --- --uninstall checks its remove tokens first ------------------------
reset_move_home
export STUB_GH_DENY="repos/acme/old/actions/runners/remove-token"
if run_case "--uninstall, a remove token refused" 1 uninstall; then
    untouched "--uninstall, a remove token refused"
    expect "--uninstall, a remove token refused" "cache trim daemon kept" lacks "$LOG" remove_trim_daemon
fi
export STUB_GH_DENY=""
if run_case "--uninstall" 0 uninstall; then
    expect "--uninstall" "each runner removed with its own target's token" \
        has "$LOG" "config general-9 remove token=tok:repos/acme/old/actions/runners/remove-token"
    expect "--uninstall" "folders deleted" [ -z "$(ls "$HOME_DIR")" ]
    expect "--uninstall" "summary names each runner removed" \
        eval '[[ "$OUT" == *"wt-mac-general-9: unregistered from acme/old, folder deleted"* && "$OUT" == *"wt-mac-swift: unregistered from acme/repo, folder deleted"* ]]'
    expect "--uninstall" "no still-listed line" lacks "$OUT" "still listed"
fi

# --- unregistering fails: dropped locally, registered anew -------------
reset_move_home
export STUB_REMOVE_FAIL=1
if run_case "unregister fails" 0 case_move; then
    expect "unregister fails" "named for removal by hand" has "$OUT" "could not unregister wt-mac-swift from acme/repo"
    expect "unregister fails" "registered at the organization anyway" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme" ]
fi
# ... and a failure after it: the EXIT note says the same, and the stray
# whose folder was deleted is not called unregistered.
reset_move_home
export STUB_REG_FAIL=1
if run_case "unregister falls back, then registration fails" 1 case_move; then
    expect "fallback, then failure" "stray: folder deleted, still listed" \
        has "$OUT" "  wt-mac-general-9: folder deleted, still listed at acme/old (GitHub could not be told"
    expect "fallback, then failure" "stray not called unregistered" lacks "$OUT" "wt-mac-general-9: unregistered"
    expect "fallback, then failure" "swift: still listed, not registered at the new target" \
        has "$OUT" "  wt-mac-swift: still listed at acme/repo (GitHub could not be told: remove it there under Settings → Actions → Runners); registering it at acme did not finish: it may be partly registered at acme"
    expect "fallback, then failure" "one line per runner" eval 'once wt-mac-general-9 && once wt-mac-swift'
    expect "fallback, then failure" "no false claim" lacks "$OUT" "No runner was unregistered or registered."
fi
unset STUB_REG_FAIL
reset_move_home
if run_case "--uninstall, unregister fails" 0 uninstall; then
    expect "--uninstall, unregister fails" "names the runners still registered" \
        has "$OUT" "wt-mac-general-9: folder deleted, still listed at acme/old (GitHub could not be told"
    expect "--uninstall, unregister fails" "one line per runner" \
        eval 'once wt-mac-general-9 && once wt-mac-swift && once wt-mac-general-1'
fi
unset STUB_REMOVE_FAIL

# --- no github.com URL: left as it is ----------------------------------
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://ghe.example.com/acme"
runner_dir "$HOME_DIR" general-1 "https://github.com/acme"
if run_case "no github.com URL" 0 case_move; then
    expect "no github.com URL" "left as it is" has "$OUT" "wt-mac-swift: no github.com URL in its .runner; left as it is"
    expect "no github.com URL" "not unregistered" lacks "$LOG" "config swift"
    expect "no github.com URL" ".runner unchanged" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://ghe.example.com/acme" ]
fi

# --- a new folder is registered to the target --------------------------
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme"
if run_case "new folder" 0 case_plain; then
    expect "new folder" "registered to the runners' current target from the tarball" \
        [ "$(url_of "$HOME_DIR/actions-runner-general-1")" = "https://github.com/acme" ]
    expect "new folder" "swift untouched" lacks "$LOG" "config swift"
    expect "new folder" "summary: registered, swift not named" eval \
        'has "$OUT" "SUMMARY wt-mac-general-1: registered at acme; not running until ci logs in again" && lacks "$OUT" "wt-mac-swift:"'
fi
# Its registration fails: it may be partly registered, so something changed.
rm -rf "$HOME_DIR/actions-runner-general-1"
export STUB_REG_FAIL=1
if run_case "new folder, registration fails" 1 case_plain; then
    expect "new folder, registration fails" "named as maybe partly registered" \
        has "$OUT" "  wt-mac-general-1: stopped while being registered at acme: it may be partly registered there"
    expect "new folder, registration fails" "no claim that nothing changed" lacks "$OUT" "No runner was unregistered or registered."
fi
unset STUB_REG_FAIL

# A stale (absent) registration whose new registration then fails: still the
# stale line, with the maybe-partly-registered warning.
reset_move_home
export STUB_UNKNOWN="wt-mac-swift" STUB_REG_FAIL=1
if run_case "stale runner, registration fails" 1 case_move; then
    expect "stale runner, registration fails" "stale line, partly registered" \
        has "$OUT" "  wt-mac-swift: not listed at acme/repo (a stale registration); registering it at acme did not finish: it may be partly registered at acme"
fi
unset STUB_UNKNOWN STUB_REG_FAIL
# A moved runner whose configuring then fails is not "moved".
reset_move_home
case_configure_fails() { configure_runner() { return 1; }; rm -rf "$HOME_DIR/actions-runner-general-9"; case_move; }
if run_case "configure fails after a move" 1 case_configure_fails; then
    expect "configure fails" "registered, LaunchAgent missing, run again" \
        has "$OUT" "wt-mac-swift: registered at acme, but its LaunchAgent setup did not finish: run this script again"
    expect "configure fails" "not called moved" lacks "$OUT" "wt-mac-swift: moved"
fi
# ... and the same for a new folder.
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme"
case_configure_fails_new() { configure_runner() { [ "$2" != general-1 ] || return 1; }; case_plain; }
if run_case "configure fails, new folder" 1 case_configure_fails_new; then
    expect "configure fails, new folder" "not called registered; run again" \
        has "$OUT" "wt-mac-general-1: registered at acme, but its LaunchAgent setup did not finish"
    expect "configure fails, new folder" "no 'not running until' claim" lacks "$OUT" "wt-mac-general-1: registered at acme; not running"
fi

# --- --move skips a busy runner, or one whose state is unknown ---------
reset_move_home
export STUB_BUSY="wt-mac-swift"
if run_case "--move, a busy runner" 0 case_move; then
    expect "--move, a busy runner" "says it is left" has "$OUT" "wt-mac-swift: running a job at acme/repo"
    expect "--move, a busy runner" "not unregistered" lacks "$LOG" "config swift remove"
    expect "--move, a busy runner" "still at the repository" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme/repo" ]
    expect "--move, a busy runner" "the idle one moved" \
        [ "$(url_of "$HOME_DIR/actions-runner-general-1")" = "https://github.com/acme" ]
    expect "--move, a busy runner" "asked by name at the old target" \
        has "$LOG" "gh api repos/acme/repo/actions/runners?name=wt-mac-swift&per_page=100"
fi
unset STUB_BUSY
reset_move_home
export STUB_BUSY_FAIL="wt-mac-swift" STUB_JUNK="wt-mac-general-1"
if run_case "--move, state unreadable" 0 case_move; then
    expect "--move, state unreadable" "both left" eval '[[ "$LOG" != *"config swift remove"* && "$LOG" != *"config general-1 remove"* ]]'
    expect "--move, state unreadable" "both named" eval '[[ "$OUT" == *"wt-mac-swift: running a job"* && "$OUT" == *"wt-mac-general-1: running a job"* ]]'
fi
unset STUB_BUSY_FAIL STUB_JUNK
reset_move_home
export STUB_FULLPAGE="wt-mac-swift"
if run_case "--move, full page without the runner" 0 case_move; then
    expect "--move, full page" "not taken for absent: left" \
        eval '[[ "$LOG" != *"config swift remove"* && "$OUT" == *"wt-mac-swift: running a job"* ]]'
fi
unset STUB_FULLPAGE
# A runner GitHub lists nowhere at its old place: its registration is stale,
# so only its local registration is dropped (no remove call against the old
# target) and the folder is registered to the new target.
reset_move_home
export STUB_UNKNOWN="wt-mac-swift"
if run_case "--move, runner absent on GitHub" 0 case_move; then
    expect "--move, runner absent" "says it registers the folder to the new target" \
        has "$OUT" "wt-mac-swift: GitHub lists no such runner at acme/repo; registering this folder to acme"
    expect "--move, runner absent" "no remove call for it" lacks "$LOG" "config swift remove"
    expect "--move, runner absent" "no advice to remove it by hand" eval '[[ "$OUT" != *"remove it there"* && "$OUT" != *"could not unregister"* ]]'
    expect "--move, runner absent" "the other runner still unregistered remotely" has "$LOG" "config general-1 remove"
    expect "--move, runner absent" "registered to the organization with --replace" \
        eval '[ "$(url_of "$HOME_DIR/actions-runner-swift")" = https://github.com/acme ] && [[ "$LOG" == *"config swift "*"--replace"* ]]'
    expect "--move, runner absent" "not skipped" lacks "$OUT" "wt-mac-swift: running a job"
fi
unset STUB_UNKNOWN
# The busy check asks for the registration the folder's .runner records
# (agentName, agentId), not the folder's own wt-mac-<name>.
reset_move_home
runner_ident "$HOME_DIR" swift old-host-swift 1
export STUB_UNKNOWN="wt-mac-swift"
if run_case "--move, registered under another name" 0 case_move; then
    expect "--move, another name" "asked by the registered name" has "$LOG" "runners?name=old-host-swift&per_page=100"
    expect "--move, another name" "not taken for absent: removed at the old target" \
        has "$LOG" "config swift remove token=tok:repos/acme/repo/actions/runners/remove-token"
    expect "--move, another name" "registered to the organization" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme" ]
fi
unset STUB_UNKNOWN
reset_move_home
runner_ident "$HOME_DIR" swift old-host-swift 7
export STUB_ID=7
if run_case "--move, the recorded id listed" 0 case_move; then
    expect "--move, the recorded id listed" "moved, removed remotely" eval \
        '[[ "$LOG" == *"config swift remove"* ]] && [ "$(url_of "$HOME_DIR/actions-runner-swift")" = https://github.com/acme ]'
fi
unset STUB_ID
reset_move_home
runner_ident "$HOME_DIR" swift wt-mac-swift 7
if run_case "--move, the name listed with another id" 0 case_move; then
    expect "--move, another id" "not this registration: left, not taken for absent" \
        eval '[[ "$LOG" != *"config swift "* && "$OUT" == *"wt-mac-swift: running a job at acme/repo"* ]]'
    expect "--move, another id" "still at the repository" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme/repo" ]
fi
reset_move_home
runner_ident "$HOME_DIR" swift old-host-swift 7
export STUB_UNKNOWN="old-host-swift"
if run_case "--move, the registered name absent" 0 case_move; then
    expect "--move, registered name absent" "stale: says so with the registered name" \
        has "$OUT" "wt-mac-swift (registered there as old-host-swift): GitHub lists no such runner at acme/repo"
    expect "--move, registered name absent" "no remove call for it" lacks "$LOG" "config swift remove"
    expect "--move, registered name absent" "summary: stale, then moved" has "$OUT" "SUMMARY wt-mac-swift: moved from acme/repo to acme"
fi
unset STUB_UNKNOWN
# A registration under another name that GitHub cannot be told to remove: the
# by-hand line names the registration, not the folder's name.
reset_move_home
runner_ident "$HOME_DIR" swift old-host-swift 1
export STUB_REMOVE_FAIL=1
if run_case "--move, other name, remote removal fails" 0 case_move; then
    expect "other name, removal fails" "the could-not line names the registration" \
        has "$OUT" "could not unregister wt-mac-swift (registered as old-host-swift (id 1)) from acme/repo"
    expect "other name, removal fails" "the summary names the registration" \
        has "$OUT" "SUMMARY wt-mac-swift: registered at acme, not running until ci logs in again; still listed at acme/repo too (GitHub could not be told: remove it there, registered as old-host-swift (id 1), under Settings"
fi
unset STUB_REMOVE_FAIL
# A runner registered under another name moves; its registration then fails:
# the EXIT note has its line and does not claim that nothing changed.
# Only this runner is in the home, so no other runner's state masks its own.
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme/repo"
runner_ident "$HOME_DIR" swift old-host-swift 1
export STUB_REG_FAIL=1
if run_case "--move, other name, registration fails" 1 case_move; then
    expect "other name, registration fails" "the runner's line is there" \
        has "$OUT" "  wt-mac-swift: unregistered from acme/repo; registering it at acme did not finish"
    expect "other name, registration fails" "no claim that nothing changed" lacks "$OUT" "No runner was unregistered or registered."
fi
unset STUB_REG_FAIL
# A pretty-printed .runner (a value on the line after its key) is read by that
# name; a .runner that is not valid JSON, or whose name or id has the wrong
# type, leaves the runner registered, without a busy lookup.
reset_move_home
printf '{\n  "agentId":\n    5,\n  "agentName":\n    "old-host-swift",\n  "gitHubUrl": "https://github.com/acme/repo"\n}\n' > "$HOME_DIR/actions-runner-swift/.runner"
export STUB_ID=5
if run_case "--move, pretty-printed .runner" 0 case_move; then
    expect "pretty-printed .runner" "looked up by that name" has "$LOG" "runners?name=old-host-swift&per_page=100"
    expect "pretty-printed .runner" "not looked up by the folder name" lacks "$LOG" "runners?name=wt-mac-swift&"
fi
unset STUB_ID
for bad in '{ "gitHubUrl": "https://github.com/acme/repo", "agentName": "x"' \
    '{ "gitHubUrl": "https://github.com/acme/repo", "agentName": 7 }' \
    '{ "gitHubUrl": "https://github.com/acme/repo", "agentName": "x", "agentId": "5" }' \
    '{ "gitHubUrl": "https://github.com/acme/repo", "agentName": "x" }{ "agentName": "y" }' \
    '{ "gitHubUrl": "https://github.com/acme/repo", "agentName": "x\n" }'; do
    # Only this runner is in the home, so any runner-list query is its own.
    fresh_home; HOME_DIR=$NEW_HOME
    runner_dir "$HOME_DIR" swift "https://github.com/acme/repo"
    printf '%s\n' "$bad" > "$HOME_DIR/actions-runner-swift/.runner"
    if run_case "--move, corrupt .runner" 0 case_move; then
        expect "--move, corrupt .runner" "left registered, no lookup of any name, not unregistered" \
            eval '[[ "$LOG" != *"config swift "* && "$LOG" != *"actions/runners?name="* && "$OUT" == *"wt-mac-swift"*"running a job at acme/repo"* ]]'
        expect "--move, corrupt .runner" "still at the repository" \
            [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme/repo" ]
    fi
done
# The second runner's .runner is unreadable: its line does not name the first
# runner's registration.
reset_move_home
runner_ident "$HOME_DIR" swift old-host-s 1
printf '{ "gitHubUrl": "https://github.com/acme/repo", "agentName": 7 }\n' > "$HOME_DIR/actions-runner-general-1/.runner"
if run_case "--move, second .runner unreadable" 0 case_move; then
    expect "second .runner unreadable" "the first moved" has "$LOG" "config swift remove"
    expect "second .runner unreadable" "the second is left" has "$OUT" "wt-mac-general-1: running a job"
    expect "second .runner unreadable" "the second's line has no stale name" lacks "$OUT" "(registered there as old-host-s)"
fi
reset_move_home
runner_ident "$HOME_DIR" swift 'bad name' 1
if run_case "--move, a .runner name that is not plain" 0 case_move; then
    expect "--move, name not plain" "left, no lookup" \
        eval '[[ "$LOG" != *"config swift "* && "$LOG" != *"name=bad"* && "$OUT" == *"wt-mac-swift (registered there as bad name): running a job"* ]]'
fi
# An answer that is not a complete list is unreadable, not "absent": skipped.
for bad in STUB_BADCOUNT STUB_BADROW STUB_TWOOBJ; do
    reset_move_home
    export "$bad=wt-mac-swift"
    if run_case "--move, $bad answer" 0 case_move; then
        expect "--move, $bad" "left registered, not taken for absent" \
            eval '[[ "$LOG" != *"config swift "* && "$OUT" == *"wt-mac-swift: running a job"* ]]'
    fi
    unset "$bad"
done

# --- a new folder elsewhere than runners left in place → refused -------
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme/repo"
case_org_nomove() { ORG=acme; migrate; }
if run_case "--org without --move, new folder" 1 case_org_nomove; then
    expect "--org without --move, new folder" "says how" has "$OUT" "move them all with --move, or leave out --org/--repo"
    expect "--org without --move, new folder" "no token, no config" eval '[[ "$LOG" != *"config "* && "$LOG" != *"gh "* ]]'
    expect "--org without --move, new folder" "no folder created" [ ! -d "$HOME_DIR/actions-runner-general-1" ]
fi
if run_case "--org --move, new folder" 0 case_move; then
    expect "--org --move, new folder" "both at the organization" eval \
        '[ "$(url_of "$HOME_DIR/actions-runner-swift")" = https://github.com/acme ] && [ "$(url_of "$HOME_DIR/actions-runner-general-1")" = https://github.com/acme ]'
fi

# --- a failure while the runners change: named, and a rerun restores ---
reset_move_home
export STUB_REG_FAIL=1
if run_case "registration fails part way" 1 case_move; then
    expect "registration fails part way" "names the runner left down" \
        has "$OUT" "  wt-mac-swift: unregistered from acme/repo; registering it at acme did not finish: it may be partly registered at acme (check both acme/repo and acme"
    expect "registration fails part way" "the removed stray named once" \
        eval 'once wt-mac-general-9 && [[ "$OUT" == *"  wt-mac-general-9: unregistered from acme/old, folder deleted"* ]]'
    expect "registration fails part way" "says how to restore" has "$OUT" "run this script again with the same arguments"
    expect "registration fails part way" "general-1 untouched" lacks "$LOG" "config general-1"
fi
unset STUB_REG_FAIL
if run_case "rerun after the failure" 0 case_move; then
    expect "rerun after the failure" "swift registered again" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme" ]
    expect "rerun after the failure" "no failure note" lacks "$OUT" "stopped while changing"
fi

# --- the EXIT trap names what really happened -------------------------
# Unregistering fails (the process dies inside it): the runner is not named
# as unregistered, it is named as interrupted, and the advice says to check.
reset_move_home
case_interrupted_move() {
    unregister_runner() { return 1; }
    rm -rf "$HOME_DIR/actions-runner-general-9"
    case_move
}
if run_case "unregister interrupted" 1 case_interrupted_move; then
    expect "unregister interrupted" "named as interrupted" has "$OUT" "  wt-mac-swift: stopped while being unregistered from acme/repo: it may still be registered there"
    expect "unregister interrupted" "not named unregistered" lacks "$OUT" "wt-mac-swift: unregistered"
    expect "unregister interrupted" "no claim that nothing changed" lacks "$OUT" "No runner was unregistered or registered."
fi
# A runner removed by the first loop, then a failure: "no runner was
# unregistered" would be untrue.
reset_move_home
case_removed_then_fail() {
    configure_runner() { return 1; }
    ORG=acme MOVE=1
    validate_args
    infer_target "$HOME_DIR"
    plan_runners "$HOME_DIR"
    preflight
    apply_runners 501 "$TMP/runner.tar.gz" /usr/bin
}
if run_case "removed, then a failure" 1 case_removed_then_fail; then
    expect "removed, then a failure" "names the removed stray" has "$OUT" "  wt-mac-general-9: unregistered from acme/old, folder deleted"
    expect "removed, then a failure" "configure failed: registered, no LaunchAgent, not moved, once" \
        eval '[[ "$OUT" == *"  wt-mac-swift: registered at acme, but its LaunchAgent setup did not finish: run this script again"* && "$OUT" != *"wt-mac-swift: moved"* ]] && once wt-mac-swift'
    expect "removed, then a failure" "no false claim" lacks "$OUT" "No runner was unregistered or registered."
fi
reset_move_home
# The folder's deletion fails right after a real unregistering: nothing is
# "interrupted while unregistering" any more.
reset_move_home
case_rm_fails() {
    sudo() { if [ "$1 $2" = "rm -rf" ]; then return 1; fi; command sudo "$@"; }
    ORG=acme MOVE=1
    validate_args
    infer_target "$HOME_DIR"
    plan_runners "$HOME_DIR"
    preflight
    apply_runners 501 "$TMP/runner.tar.gz" /usr/bin
}
if run_case "folder deletion fails after unregistering" 1 case_rm_fails; then
    expect "folder deletion fails" "not named as interrupted unregistering" lacks "$OUT" "stopped while being unregistered"
    expect "folder deletion fails" "named as unregistered, folder not deleted" \
        has "$OUT" "  wt-mac-general-9: unregistered from acme/old; its folder is not (fully) deleted"
    expect "folder deletion fails" "no claim that nothing changed" lacks "$OUT" "No runner was unregistered or registered."
    expect "folder deletion fails" "named once" once wt-mac-general-9
fi
# The same through --uninstall: the EXIT note now covers it too.
reset_move_home
case_uninstall_rm_fails() {
    sudo() { if [ "$1 $2" = "rm -rf" ]; then return 1; fi; command sudo "$@"; }
    UNINSTALL=1
    uninstall
}
if run_case "--uninstall, folder deletion fails" 1 case_uninstall_rm_fails; then
    expect "--uninstall, folder deletion fails" "named as unregistered, folder not deleted" \
        grep -qE "^  wt-mac-[a-z0-9-]+: unregistered from acme/(repo|old); its folder is not \(fully\) deleted$" <<< "$OUT"
    expect "--uninstall, folder deletion fails" "says to run --uninstall again" has "$OUT" "run this script with --uninstall again"
fi
# --uninstall stopped inside an unregistering: that runner may still be registered.
reset_move_home
case_uninstall_interrupted() {
    unregister_runner() { return 1; }
    UNINSTALL=1
    uninstall
}
if run_case "--uninstall, unregister interrupted" 1 case_uninstall_interrupted; then
    expect "--uninstall, unregister interrupted" "named as interrupted (the first folder find lists)" eval \
        'grep -qE "^  wt-mac-[a-z0-9-]+: stopped while being unregistered from acme/(repo|old): it may still be registered there" <<< "$OUT"'
    expect "--uninstall, unregister interrupted" "no claim that nothing changed" lacks "$OUT" "No runner was unregistered or registered."
fi
# A runner left busy is no change: with a failure after it, nothing changed.
reset_move_home
case_left_then_fail() {
    configure_runner() { return 1; }
    rm -rf "$HOME_DIR/actions-runner-general-9"
    case_move
}
export STUB_BUSY="wt-mac-swift"
if run_case "left busy, then a failure" 1 case_left_then_fail; then
    expect "left busy, then a failure" "named as left" has "$OUT" "  wt-mac-swift: left registered to acme/repo: running a job there"
    expect "left busy, then a failure" "nothing changed" has "$OUT" "No runner was unregistered or registered."
fi
unset STUB_BUSY
case_nothing_changed() {
    configure_runner() { return 1; }
    rm -rf "$HOME_DIR/actions-runner-general-9"
    migrate
}
if run_case "failure before any change" 1 case_nothing_changed; then
    expect "failure before any change" "says nothing was changed" has "$OUT" "No runner was unregistered or registered."
fi

# --- which repository's fork PRs must wait -----------------------------
fork_repo() { validate_args; infer_target "$HOME_DIR"; resolve_fork_repo; echo "FORK=$FORK_REPO"; }
fresh_home; HOME_DIR=$NEW_HOME
case_fork_org_default() { ORG=aiwatchtowers; fork_repo; }
if run_case "fork repo: the default repository's organization" 0 case_fork_org_default; then
    expect "fork repo: default org" "the default repository" has "$OUT" "FORK=aiwatchtowers/watchtower"
fi
case_fork_org_repo() { ORG=acme REPO=acme/pub REPO_SET=1; fork_repo; }
if run_case "fork repo: --org with --repo" 0 case_fork_org_repo; then
    expect "fork repo: --org with --repo" "--repo" has "$OUT" "FORK=acme/pub"
fi
case_fork_org_only() { ORG=acme; fork_repo; }
if run_case "fork repo: another organization, no --repo" 1 case_fork_org_only; then
    expect "fork repo: another org" "asks for --repo" has "$OUT" "with --repo acme/NAME"
fi
case_fork_repo() { REPO=acme/pub REPO_SET=1; fork_repo; }
if run_case "fork repo: --repo target" 0 case_fork_repo; then
    expect "fork repo: --repo target" "that repository" has "$OUT" "FORK=acme/pub"
fi
runner_dir "$HOME_DIR" swift "https://github.com/acme/custom"
if run_case "fork repo: inferred repository" 0 fork_repo; then
    expect "fork repo: inferred repository" "the runners' repository" has "$OUT" "FORK=acme/custom"
fi
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme"
if run_case "fork repo: inferred other organization" 1 fork_repo; then
    expect "fork repo: inferred other org" "asks for --repo" has "$OUT" "with --repo acme/NAME"
fi

# --- install(): order of the checks and the changes --------------------
install_stubs() {
    check_owner_home() { :; }
    ensure_user() { echo "ensure_user" >> "$STUB_LOG"; }
    ensure_tools() { echo "ensure_tools" >> "$STUB_LOG"; }
    download_runner() { echo "download" >> "$STUB_LOG"; echo "$TMP/runner.tar.gz"; }
    install_trim_daemon() { echo "install_trim_daemon" >> "$STUB_LOG"; }
    gui_session() { return 1; }
    brew() { echo /opt/homebrew; }
}
run_install() { validate_args; install_stubs; install; }
line_of() { grep -n -m1 -- "$1" <<< "$LOG" | cut -d: -f1; }
nth_line_of() { grep -n -- "$1" <<< "$LOG" | sed -n "${2}p" | cut -d: -f1; }
installed_nothing() { # <label>
    expect "$1" "nothing installed, no policy set" eval \
        '[[ "$LOG" != *ensure_user* && "$LOG" != *ensure_tools* && "$LOG" != *download* && "$LOG" != *"-X PUT"* && "$LOG" != *"config "* ]]'
}
reset_move_home
inst_move() { ORG=acme REPO=acme/repo REPO_SET=1 MOVE=1; run_install; }
if run_case "install --org --move" 0 inst_move; then
    first_tok=$(line_of "registration-token")
    second_tok=$(nth_line_of "registration-token" 2)
    expect "install --org --move" "tokens got before the policy, the policy before ensure_user" \
        eval '[ "$first_tok" -lt "$(line_of "X PUT repos/acme/repo/")" ] && [ "$(line_of "X PUT repos/acme/repo/")" -lt "$(line_of ensure_user)" ]'
    expect "install --org --move" "ensure_tools and the download before the fresh tokens" \
        eval '[ -n "$second_tok" ] && [ "$(line_of ensure_tools)" -lt "$second_tok" ] && [ "$(line_of download)" -lt "$second_tok" ]'
    expect "install --org --move" "fresh tokens before the first runner change" \
        eval '[ "$second_tok" -lt "$(line_of "^config ")" ]'
    expect "install --org --move" "the organization's own policy set too" has "$LOG" "X PUT orgs/acme/actions/permissions/fork-pr-contributor-approval"
    expect "install --org --move" "runners moved, trim daemon installed" eval \
        '[ "$(url_of "$HOME_DIR/actions-runner-swift")" = https://github.com/acme ] && [[ "$LOG" == *install_trim_daemon* ]]'
fi
# A runner registered under another name was moved while ci is logged in.
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme/repo"
runner_ident "$HOME_DIR" swift old-host-swift 1
# A second runner, busy, stays where it is (a new one would be "registered").
runner_dir "$HOME_DIR" general-1 "https://github.com/acme/repo"
export STUB_BUSY="wt-mac-general-1"
inst_move_gui() { ORG=acme REPO=acme/repo REPO_SET=1 MOVE=1; validate_args; install_stubs; gui_session() { return 0; }; install; }
if run_case "install --move, other name, logged in" 0 inst_move_gui; then
    expect "install, other name, logged in" "the registered runners are not running" \
        has "$OUT" "Those this run registered (below) are not running"
fi
unset STUB_BUSY
reset_move_home
inst_split() { ORG=acme REPO=acme/repo REPO_SET=1; run_install; }
rm -rf "$HOME_DIR/actions-runner-general-1"
if run_case "install --org, no --move, new folder" 1 inst_split; then
    expect "install --org, no --move, new folder" "refused as a split" has "$OUT" "splitting them"
    installed_nothing "install --org, no --move, new folder"
fi
reset_move_home
inst_org_norepo() { ORG=acme MOVE=1; run_install; }
if run_case "install --org acme, no --repo" 1 inst_org_norepo; then
    expect "install --org acme, no --repo" "asks for --repo" has "$OUT" "with --repo acme/NAME"
    expect "install --org acme, no --repo" "no gh call" lacks "$LOG" "gh "
    installed_nothing "install --org acme, no --repo"
fi
reset_move_home
export STUB_GH_DENY="orgs/acme/actions/runners/registration-token"
if run_case "install, a token refused" 1 inst_move; then
    expect "install, a token refused" "says why" has "$OUT" "admin:org"
    installed_nothing "install, a token refused"
fi
export STUB_GH_DENY=""
fresh_home; HOME_DIR=$NEW_HOME
runner_dir "$HOME_DIR" swift "https://github.com/acme/custom"
runner_dir "$HOME_DIR" general-1 "https://github.com/acme/custom"
inst_plain() { run_install; }
if run_case "install, no arguments, runners at a repository" 0 inst_plain; then
    expect "install, no arguments" "policy on the runners' repository" \
        has "$LOG" "X PUT repos/acme/custom/actions/permissions/fork-pr-contributor-approval"
    expect "install, no arguments" "no organization policy" lacks "$LOG" "X PUT orgs/"
fi

# --move leaves a busy runner: the final summary names it and the consequence.
reset_move_home
export STUB_BUSY="wt-mac-swift"
if run_case "install --move, a busy runner" 0 inst_move; then
    expect "install --move, a busy runner" "summary names the runner and its old target" \
        has "$OUT" $'\nwt-mac-swift: left registered to acme/repo: running a job there, or its state could not be read'
    expect "install --move, a busy runner" "the moved one named as moved" \
        has "$OUT" $'\nwt-mac-general-1: moved from acme/repo to acme'
    expect "install --move, a busy runner" "says the runners are split, what a plain run and a named run do" \
        eval '[[ "$OUT" == *"registered to two targets"* && "$OUT" == *"with no --org/--repo refuses"* && "$OUT" == *"a run naming the target needs --move"* ]]'
fi
# Every runner busy: none moved, so no split warning.
reset_move_home
export STUB_BUSY="wt-mac-swift wt-mac-general-1"
if run_case "install --move, every runner busy" 0 inst_move; then
    expect "install --move, every runner busy" "names them, no split warning" \
        eval '[[ "$OUT" == *"wt-mac-swift: left registered"* && "$OUT" == *"wt-mac-general-1: left registered"* && "$OUT" != *"two targets"* && "$OUT" == *"run again with the same --move arguments"* ]]'
fi
unset STUB_BUSY
# The same failure through install(): GitHub was not told, so the final
# summary names the runner as still registered at its old target.
reset_move_home
export STUB_REMOVE_FAIL=1
if run_case "install --move, unregister fails" 0 inst_move; then
    expect "install --move, unregister fails" "summary names it with its old target" \
        has "$OUT" $'\nwt-mac-general-9: folder deleted, still listed at acme/old'
    expect "install --move, unregister fails" "swift: registered, still listed at the old target" \
        has "$OUT" $'\nwt-mac-swift: registered at acme, not running until ci logs in again; still listed at acme/repo too'
    expect "install --move, unregister fails" "general-1: registered, still listed at the old target" \
        has "$OUT" $'\nwt-mac-general-1: registered at acme, not running until ci logs in again; still listed at acme/repo too'
    expect "install --move, unregister fails" "one line per runner" \
        eval 'once wt-mac-general-9 && once wt-mac-swift && once wt-mac-general-1'
fi
unset STUB_REMOVE_FAIL
# A real unregistration is never called "still registered".
reset_move_home
if run_case "install --move, unregister works" 0 inst_move; then
    expect "install --move, unregister works" "no still-listed note" lacks "$OUT" "still listed"
    expect "install --move, unregister works" "swift named as moved" has "$OUT" $'\nwt-mac-swift: moved from acme/repo to acme'
    expect "install --move, unregister works" "each runner named once" eval 'once wt-mac-swift && once wt-mac-general-1 && once wt-mac-general-9'
fi

reset_move_home
if run_case "install --move, nothing left" 0 inst_move; then
    expect "install --move, nothing left" "no runner named left" lacks "$OUT" "left registered"
fi

# A first install (no ci home): the destination is checked before anything is
# provisioned or the fork PR policy set.
first_install() {
    id() { return 1; }
    ci_home() { echo "$HOME_DIR"; }
    install_stubs
    ensure_user() { echo "ensure_user" >> "$STUB_LOG"; mkdir -p "$HOME_DIR"; id() { echo 501; }; }
    validate_args
    install
}
inst_first_group() { ORG=acme REPO=acme/repo REPO_SET=1 RUNNER_GROUP=mac; first_install; }
HOME_DIR="$TMP/home-first-1"
export HOME_DIR STUB_GROUPS=$'Default\nother'
if run_case "first install, group typo" 1 inst_first_group; then
    expect "first install, group typo" "says so" has "$OUT" "acme has no runner group named mac"
    installed_nothing "first install, group typo"
    expect "first install, group typo" "no ci home created" [ ! -d "$HOME_DIR" ]
fi
export STUB_GH_DENY="orgs/acme/actions/runners/registration-token" STUB_GROUPS=$'Default\nmac'
if run_case "first install, token refused" 1 inst_first_group; then
    expect "first install, token refused" "says why" has "$OUT" "admin:org"
    installed_nothing "first install, token refused"
fi
export STUB_GH_DENY=""
HOME_DIR="$TMP/home-first-2"
if run_case "first install, all good" 0 inst_first_group; then
    expect "first install, all good" "token and group checked before the policy and ensure_user" \
        eval '[ "$(line_of "runner-groups")" -lt "$(line_of "X PUT repos/acme/repo/")" ] && [ "$(line_of registration-token)" -lt "$(line_of "X PUT repos/acme/repo/")" ] && [ "$(line_of "X PUT repos/acme/repo/")" -lt "$(line_of ensure_user)" ]'
    expect "first install, all good" "full plan and fresh tokens after the tools" \
        eval '[ "$(line_of ensure_tools)" -lt "$(nth_line_of registration-token 2)" ]'
    expect "first install, all good" "runners registered" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = https://github.com/acme ]
fi
unset STUB_GROUPS

if [ "$FAILURES" -gt 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "all setup-mac-runner migration tests passed"
