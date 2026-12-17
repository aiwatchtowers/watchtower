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
#              when <path> is in STUB_GH_DENY; the runner group listing
#              prints STUB_GROUPS (FAIL → exits 1)
#   launchctl  logs only
#   config.sh  (in each runner folder and the runner tarball) logs its
#              arguments and token; `remove` deletes .runner (fails with
#              STUB_REMOVE_FAIL=1), a registration writes .runner with --url
# configure_runner and remove_trim_daemon are replaced by loggers.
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
#     named for removal by hand, and it is registered at the new target
#   - a .runner with no github.com URL → left as it is, even with --move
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
# subshell; OUT is its output, LOG the stubs' log.
OUT="" LOG=""
run_case() {
    local label=$1 want=$2 fn=$3 rc=0
    : > "$STUB_LOG"
    OUT=$( (lib && "$fn") 2>&1) || rc=$?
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
    echo "STOPPED=$STOPPED"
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
    expect "--org --move" "moved runners named as stopped" has "$OUT" "STOPPED= wt-mac-swift wt-mac-general-1"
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
fi

# --- unregistering fails: dropped locally, registered anew -------------
reset_move_home
export STUB_REMOVE_FAIL=1
if run_case "unregister fails" 0 case_move; then
    expect "unregister fails" "named for removal by hand" has "$OUT" "could not unregister wt-mac-swift from acme/repo"
    expect "unregister fails" "registered at the organization anyway" \
        [ "$(url_of "$HOME_DIR/actions-runner-swift")" = "https://github.com/acme" ]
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
fi

if [ "$FAILURES" -gt 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "all setup-mac-runner migration tests passed"
