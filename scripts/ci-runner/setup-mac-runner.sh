#!/bin/bash
# Sets up the owner's Mac as Watchtower's self-hosted CI (see README.md next
# to this file): a standard macOS user `ci` and six GitHub Actions runners
# under it, each a LaunchAgent that ci's login loads into its Aqua session —
#
#   ~ci/actions-runner-swift      label wt-swift    (Swift Test)
#   ~ci/actions-runner-general-N  label wt-general  (the private repository's
#                                 jobs), N = 1..5
#
# .github/workflows/ci.yml sends Swift Test here only while wt-swift is online
# (scripts/ci-pick-runner.sh); every other job runs on GitHub-hosted runners.
#
# Run it as yourself (not root) with `gh` signed in as a repository admin (an
# organization admin with the admin:org scope for organization runners); it
# asks for your sudo password. Safe to run again: it creates what is missing,
# rewrites each runner's PATH, environment and LaunchAgent, and removes every
# other actions-runner-* folder in ci's home (ci serves these runners only).
# A runner stays registered where it is (a repository or the organization)
# unless --move asks to move it. It also installs a LaunchDaemon (as ci) that
# trims ci's Go and golangci-lint caches once a day, while no job runs
# (trim-ci-caches.sh, README.md "Cache trim"). It never starts a runner:
# ci's login does, so after a run that changed anything, log ci out (while no
# job runs) and in again.
#
# Usage: scripts/ci-runner/setup-mac-runner.sh [--uninstall]
#            [--repo OWNER/NAME | --org ORG [--runnergroup GROUP] [--repo OWNER/NAME]]
#            [--move] [--xcode /Applications/Xcode.app] [--allow-open-home]
#
#   --uninstall        stop, unregister and delete the runners and the
#                      cache trim daemon and script (the ci user and its caches stay; the script prints how to
#                      remove the user). Checks first that GitHub hands out a
#                      remove token for every place a runner is registered
#   --repo             register the runners to this repository (default
#                      aiwatchtowers/watchtower when nothing is registered
#                      yet); with --org, only the public repository whose fork
#                      PR approval policy the script sets (its owner must be
#                      ORG; needed when ORG is not aiwatchtowers)
#   --org              register the runners at organization level instead, so
#                      every repository the organization's runner group allows
#                      can use them (README.md "Organization runners")
#   --move             move runners registered somewhere else (a repository,
#                      or another organization) to --org / --repo: one at a
#                      time, each is unregistered there and registered again
#                      in the same folder, keeping its _work. A runner
#                      running a job (or whose state GitHub does not give)
#                      is skipped: it stays, run again later. Without --move
#                      such runners stay where they are, and with neither
#                      --org nor --repo the runners' current registration is
#                      the target; a run that would register a new folder
#                      elsewhere than the existing runners stops
#   --runnergroup      with --org: the runner group to join (default: the
#                      organization's Default group); applies when a runner is
#                      registered, an already registered one stays in its group
#   --xcode            the Xcode the jobs use, through DEVELOPER_DIR (default
#                      /Applications/Xcode.app); your own xcode-select stays
#   --allow-open-home  go ahead although your home folder is readable by
#                      other users (by default the script stops: the ci user
#                      could read your ~/.config/watchtower and the live database)
#
# Before it changes anything, it gets every token it will need (the
# destination's registration token, a remove token for every place a runner
# is leaving) and checks the --runnergroup exists; any failure stops it with
# no runner changed. On a first install (no ci user home yet) only the
# destination is checked this early (the registration token, the
# --runnergroup), before the fork PR policy is set or anything is installed;
# the full plan and the tokens come right before the runners change, after
# the tools are installed, and a refusal there leaves the tools and the ci
# user in place. The tokens are got again right before the runners change (a
# token lasts an hour; installing tools may take longer). The summary, and
# the note a failure while the runners change prints, give each runner the
# run touched once, with what was done to it, and say how to bring them back.
# A runner is moved only when GitHub says its registration (the name and id
# its .runner records) is idle just before it is unregistered (a job assigned in the seconds between that
# check and the unregistering is killed: move when CI is quiet).
#
# Compatible with bash 3.2 (macOS).
set -euo pipefail

REPO="aiwatchtowers/watchtower"
REPO_SET=0
ORG=""
RUNNER_GROUP=""
MOVE=0
CI_USER="ci"
XCODE_APP="/Applications/Xcode.app"
ALLOW_OPEN_HOME=0
UNINSTALL=0
# Where the runners register: an organization or OWNER/NAME, the part of
# https://github.com/<TARGET> that config.sh takes. Empty until --org/--repo
# set it or infer_target reads it off the registered runners.
TARGET=""
# The run's plan, one line per runner folder: action|dir|current target|label
# (plan_runners), and the tokens preflight got: "kind target token" lines.
PLAN=""
TOKENS=""
# Every runner this run touched or left, one line each: "name|old target|state[|registered as]"
# (set_runner), the state set before and after each risky step, so that it is
# true wherever the run stops. Every summary (the EXIT failure note, the
# install and the uninstall summary) is written from it alone (say_runners):
# a runner appears once, with its last state.
#   unregistering    its unregistering from <old> began and has not returned:
#                    it may still be registered there; folder kept
#   down             unregistered from <old>, not registered at TARGET (yet)
#   down-listed      GitHub could not be told: local registration dropped,
#                    still listed at <old>, not registered at TARGET (yet)
#   down-stale       GitHub listed no such runner at <old>: local registration
#                    dropped, not registered at TARGET (yet)
#   moving           as down, and registering at TARGET began and has not
#                    returned: it may be partly registered there
#   moving-listed    as down-listed, registering at TARGET began (same)
#   moving-stale     as down-stale, registering at TARGET began (same)
#   configuring      registered at TARGET by this run (after down or
#                    down-stale), its LaunchAgent not installed yet
#   configuring-listed  the same, still listed at <old>
#   moved            registered at TARGET by this run and configured
#   moved-listed     the same, still listed at <old>
#   registering      a new folder's registration at TARGET began and has not
#                    returned: it may be partly registered there
#   configuring      (a new folder) registered at TARGET, no LaunchAgent yet
#   registered       a new folder registered at TARGET and configured
#   deleting         unregistered from <old> (or never registered: <old>
#                    empty), its folder not (fully) deleted
#   deleting-listed  still listed at <old>, local registration dropped, its
#                    folder not (fully) deleted
#   removed          unregistered from <old> (or never registered), folder deleted
#   removed-listed   folder deleted, still listed at <old>
#   left             --move left it registered at <old>: busy, or its state
#                    there unreadable (no change)
RUNNERS=""
# The name runner_idle asked GitHub for (the registration's own agentName).
IDLE_NAME=""
# Set by unregister_runner: the registration's own name (and id) when .runner
# records a name other than the folder's wt-mac-<name>, else empty; what the
# by-hand removal line must name.
UNREG_REG=""
# Set by unregister_runner: 1 when GitHub was told (or nothing was
# registered), 0 when it fell back to dropping the local registration only.
UNREG_TOLD=1
# The public repository whose fork PR approval policy the run sets
# (resolve_fork_repo).
FORK_REPO=""

# actions/runner release (osx-arm64). The checksum is the one in the
# release notes (<!-- BEGIN SHA osx-arm64 -->); the runner updates itself
# after registration, so a newer release needs no change here.
RUNNER_VERSION="2.338.2"
RUNNER_SHA256="25a065af409ffa317ab4d5a3b614dd15fc9c40f2172bc1b35a1b1258e919a388"
RUNNER_URL="https://github.com/actions/runner/releases/download/v${RUNNER_VERSION}/actions-runner-osx-arm64-${RUNNER_VERSION}.tar.gz"

# name:label — the folder is actions-runner-<name>, the runner wt-mac-<name>.
# Runner names show in public job logs: never the host name.
# Five: eight left a 16-core Mac at load 175-260 with the owner's own work,
# and the tests that still wait on real time failed at random (ask #1624); a
# second run's jobs queue instead of piling onto the same cores (#1705).
TRIM_LABEL="dev.watchtower.ci-cache-trim"
TRIM_PLIST="/Library/LaunchDaemons/$TRIM_LABEL.plist"
INSTANCES="swift:wt-swift general-1:wt-general general-2:wt-general general-3:wt-general general-4:wt-general general-5:wt-general"

die() {
    echo "setup-mac-runner: $*" >&2
    exit 1
}
step() { echo "==> $*"; }

# need_value <flag> <argc> <value>: the flag's value, refused when missing or empty.
need_value() {
    [ "$2" -ge 2 ] && [ -n "$3" ] || die "$1 needs a value"
}

parse_args() {
    while [ $# -gt 0 ]; do
        case "$1" in
        --uninstall) UNINSTALL=1 ;;
        --move) MOVE=1 ;;
        --repo)
            need_value "$1" $# "${2:-}"
            REPO=$2
            REPO_SET=1
            shift
            ;;
        --org)
            need_value "$1" $# "${2:-}"
            ORG=$2
            shift
            ;;
        --runnergroup)
            need_value "$1" $# "${2:-}"
            RUNNER_GROUP=$2
            shift
            ;;
        --xcode)
            need_value "$1" $# "${2:-}"
            XCODE_APP=$2
            shift
            ;;
        --allow-open-home) ALLOW_OPEN_HOME=1 ;;
        -h | --help)
            sed -n '2,/^set -euo/p' "${BASH_SOURCE[0]}" | sed '$d; s/^# \{0,1\}//'
            exit 0
            ;;
        *) die "unknown argument: $1 (see --help)" ;;
        esac
        shift
    done
}

# GitHub's charsets: a user or organization name is letters, digits and
# hyphens, not starting with one (39 at most); a repository name is letters,
# digits, '.', '_' and '-' (100 at most), never "." or "..".
valid_owner() {
    case "$1" in
    '' | -* | *[!A-Za-z0-9-]*) return 1 ;;
    esac
    [ "${#1}" -le 39 ]
}
valid_repo_name() {
    case "$1" in
    '' | . | .. | *[!A-Za-z0-9._-]*) return 1 ;;
    esac
    [ "${#1}" -le 100 ]
}
# valid_target <ORG | OWNER/NAME>
valid_target() {
    case "$1" in
    */*/*) return 1 ;;
    */*) valid_owner "${1%%/*}" && valid_repo_name "${1#*/}" ;;
    *) valid_owner "$1" ;;
    esac
}

validate_args() {
    case "$REPO" in
    */*) valid_target "$REPO" || die "--repo must be OWNER/NAME, not $REPO" ;;
    *) die "--repo must be OWNER/NAME, not $REPO" ;;
    esac
    [ -z "$ORG" ] || valid_owner "$ORG" || die "--org must be an organization name, not $ORG"
    [ -z "$RUNNER_GROUP" ] || [ -n "$ORG" ] || die "--runnergroup needs --org (runner groups are organization-level)"
    if [ -n "$ORG" ] && [ "$REPO_SET" -eq 1 ] &&
        [ "$(lower "${REPO%%/*}")" != "$(lower "$ORG")" ]; then
        die "--repo $REPO is not in organization $ORG"
    fi
    if [ -n "$ORG" ]; then
        TARGET=$ORG
    elif [ "$REPO_SET" -eq 1 ]; then
        TARGET=$REPO
    fi
    [ "$MOVE" -eq 0 ] || [ -n "$TARGET" ] || die "--move needs --org or --repo (where to move the runners)"
}

check_platform() {
    [ "$(uname -s)" = Darwin ] || die "macOS only"
    [ "$(uname -m)" = arm64 ] || die "Apple silicon only (the runner download is osx-arm64)"
    [ "$(id -u)" -ne 0 ] || die "run it as yourself, not with sudo"
    command -v gh >/dev/null || die "gh is not installed"
    gh auth status >/dev/null 2>&1 || die "gh is not signed in (gh auth login)"
}

# Commands as the ci user, with its own HOME.
as_ci() { sudo -u "$CI_USER" -H "$@"; }

# in_dir_as_ci <dir> <command...>: runs it as ci inside <dir>, which you may
# not be allowed to enter yourself.
in_dir_as_ci() {
    local dir=$1
    shift
    # shellcheck disable=SC2016 # expanded by the inner bash, not here
    as_ci /bin/bash -c 'cd "$1" && shift && exec "$@"' _ "$dir" "$@"
}

ci_home() {
    dscl . -read "/Users/$CI_USER" NFSHomeDirectory 2>/dev/null | awk '{print $2}'
}

# runner_token <registration-token|remove-token> <target>: a one-time token
# from GitHub for an organization (no slash) or a repository (OWNER/NAME).
runner_token() {
    local target=$2
    case "$target" in
    */*) gh api -X POST "repos/$target/actions/runners/$1" --jq .token ;;
    *) gh api -X POST "orgs/$target/actions/runners/$1" --jq .token ;;
    esac
}

# GitHub owner and repository names are case-insensitive (bash 3.2 has no ${x,,}).
lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }
same_target() { [ "$(lower "$1")" = "$(lower "$2")" ]; }

# registered_target <dir>: the organization or OWNER/NAME a runner folder is
# registered to, from the gitHubUrl its .runner file records (empty when the
# folder is not registered, or the URL is not a github.com one naming a valid
# organization or repository).
registered_target() {
    local dir=$1 url target
    sudo test -f "$dir/.runner" || return 0
    url=$(sudo cat "$dir/.runner" | tr -d '\r' |
        sed -n 's/.*"gitHubUrl"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -1)
    url=${url%/}
    case "$url" in
    https://github.com/?*) target=${url#https://github.com/} ;;
    *) return 0 ;;
    esac
    if valid_target "$target"; then
        echo "$target"
    fi
}

# cached_token <kind> <target>: the token preflight got (empty when none).
cached_token() {
    local want line
    want="$1 $(lower "$2") "
    while IFS= read -r line; do
        case "$line" in
        "$want"*)
            printf '%s' "${line#"$want"}"
            return 0
            ;;
        esac
    done <<<"$TOKENS"
}

# need_token <registration-token|remove-token> <target>: gets the token now
# and keeps it for the run (a token lasts an hour); stops when GitHub refuses.
need_token() {
    local tok
    [ -z "$(cached_token "$1" "$2")" ] || return 0
    if ! tok=$(runner_token "$1" "$2") || [ -z "$tok" ] || [ "$tok" = null ]; then
        case "$2" in
        */*) die "GitHub gave no $1 for $2 (gh must be signed in as an admin of that repository); no runner was changed" ;;
        *) die "GitHub gave no $1 for organization $2 (gh must be signed in as its admin, with the admin:org scope: gh auth refresh -h github.com -s admin:org); no runner was changed" ;;
        esac
    fi
    TOKENS="$TOKENS$1 $(lower "$2") $tok"$'\n'
}

# runner_config <dir> <token> <config.sh args...>: the token travels in the
# environment (ACTIONS_RUNNER_INPUT_TOKEN), never on a command line that
# `ps` shows to other users.
runner_config() {
    local dir=$1 token=$2
    shift 2
    # shellcheck disable=SC2016 # expanded by the inner bash, not here
    ACTIONS_RUNNER_INPUT_TOKEN=$token sudo --preserve-env=ACTIONS_RUNNER_INPUT_TOKEN \
        -u "$CI_USER" -H /bin/bash -c 'cd "$1" && shift && exec ./config.sh "$@"' _ "$dir" "$@"
}

# The plist svc.sh installed for a runner folder, if any.
service_plist() {
    local dir=$1
    if sudo test -f "$dir/.service"; then
        sudo cat "$dir/.service"
    fi
}

# aqua_agent <plist>: turns svc.sh's LaunchAgent into one that only ci's
# login loads, into its Aqua session — the only place a job reaches the
# window server (Swift Test's AppKit tests, a simulator). svc.sh's template
# sets SessionCreate, which starts the runner in a new security session cut
# off from it (no CGSession, window number 0); and a `launchctl bootstrap`
# from this script is not ci's login either.
aqua_agent() {
    local plist=$1 key
    for key in SessionCreate LimitLoadToSessionType RunAtLoad; do
        as_ci /usr/libexec/PlistBuddy -c "Delete :$key" "$plist" >/dev/null 2>&1 || true
    done
    as_ci /usr/libexec/PlistBuddy -c "Add :LimitLoadToSessionType string Aqua" "$plist"
    as_ci /usr/libexec/PlistBuddy -c "Add :RunAtLoad bool true" "$plist"
    as_ci plutil -lint -s "$plist"
}

gui_session() { sudo launchctl print "gui/$1" >/dev/null 2>&1; }

# unregister_runner <uid> <dir>: stops one runner and unregisters it from
# wherever its .runner says it is registered, keeping the folder (and its
# _work checkouts). When GitHub cannot be told, the local registration is
# dropped anyway, UNREG_TOLD is set to 0 and the runner is named for removal
# by hand. With a third argument "local" (GitHub lists no such runner) the
# remote step is skipped: only the local registration is dropped.
# Call it as a plain command (not in an if/||/&&/$(...) list), where errexit
# applies to its steps.
unregister_runner() {
    local uid=$1 dir=$2 mode=${3:-} name plist target token reg_name reg_id
    UNREG_TOLD=1
    UNREG_REG=""
    name=${dir##*/actions-runner-}
    plist=$(service_plist "$dir") || return 1
    if [ -n "$plist" ]; then
        sudo launchctl bootout "gui/$uid" "$plist" 2>/dev/null || true
        sudo rm -f "$plist" "$dir/.service" || return 1
    fi
    sudo test -f "$dir/.runner" || return 0
    if [ "$mode" != local ]; then
        runner_fields "$dir" || true
        reg_name=$RF_NAME reg_id=$RF_ID
        if [ -n "$reg_name" ] && [ "$reg_name" != "wt-mac-$name" ]; then
            UNREG_REG="$reg_name${reg_id:+ (id $reg_id)}"
        fi
        target=$(registered_target "$dir") || return 1
        if [ -n "$target" ]; then
            token=$(cached_token remove-token "$target") || return 1
            [ -n "$token" ] || token=$(runner_token remove-token "$target") || token=""
            if [ -n "$token" ] && runner_config "$dir" "$token" remove; then
                return 0
            fi
        fi
        UNREG_TOLD=0
        echo "   could not unregister wt-mac-$name${UNREG_REG:+ (registered as $UNREG_REG)} from ${target:-its repository or organization};"
        echo "   remove it there under Settings → Actions → Runners"
    fi
    sudo rm -f "$dir/.runner" "$dir/.credentials" "$dir/.credentials_rsaparams" || return 1
}

# remove_runner <uid> <dir>: stops, unregisters and deletes one runner folder.
# Call it as a plain command (errexit applies to its steps).
remove_runner() {
    local uid=$1 dir=$2 name old listed=""
    name="wt-mac-${dir##*/actions-runner-}"
    old=$(registered_target "$dir") || return 1
    step "removing $dir"
    set_runner "$name" "$old" unregistering
    unregister_runner "$uid" "$dir"
    [ "$UNREG_TOLD" -eq 1 ] || listed=-listed
    set_runner "$name" "$old" "deleting$listed" "$UNREG_REG"
    sudo rm -rf "$dir"
    set_runner "$name" "$old" "removed$listed"
}

# set_runner <name> <old target> <state> [registered as]: records a runner's
# state in RUNNERS (replacing its earlier one, in place). The registration's
# own name (UNREG_REG) is kept from the earlier line when not given again.
set_runner() {
    local line out="" found=0 n o s r
    while IFS= read -r line; do
        [ -n "$line" ] || continue
        if [ "${line%%|*}" = "$1" ]; then
            IFS='|' read -r n o s r <<<"$line"
            line="$1|$2|$3|${4-$r}"
            found=1
        fi
        out="$out$line"$'\n'
    done <<<"$RUNNERS"
    [ "$found" -eq 1 ] || out="$out$1|$2|$3|${4-}"$'\n'
    RUNNERS=$out
}

# runners_in <state>...: succeeds when a runner in RUNNERS is in one of them.
runners_in() {
    local name old state s
    while IFS='|' read -r name old state _; do
        [ -n "$name" ] || continue
        for s in "$@"; do
            [ "$state" != "$s" ] || return 0
        done
    done <<<"$RUNNERS"
    return 1
}

# runners_changed: succeeds when this run unregistered, registered or deleted
# a runner (or was doing so when it stopped).
runners_changed() {
    runners_in unregistering down down-listed down-stale moving moving-listed \
        moving-stale configuring configuring-listed moved moved-listed \
        registering registered deleting deleting-listed removed removed-listed
}

# say_runners <indent>: one line per runner in RUNNERS, with its state.
say_runners() {
    local name old state reg at by_hand
    while IFS='|' read -r name old state reg; do
        [ -n "$name" ] || continue
        at=${old:-its old target}
        by_hand="GitHub could not be told: remove it there${reg:+, registered as $reg,} under Settings → Actions → Runners"
        printf '%s%s: ' "$1" "$name"
        case "$state" in
        unregistering) echo "stopped while being unregistered from $at: it may still be registered there (check under Settings → Actions → Runners); its folder is kept" ;;
        down) echo "unregistered from $at, not registered at $TARGET (its folder and _work are kept)" ;;
        down-listed) echo "still listed at $at ($by_hand); its local registration is dropped, not registered at $TARGET (its folder and _work are kept)" ;;
        down-stale) echo "not listed at $at (a stale registration); its local registration is dropped, not registered at $TARGET (its folder and _work are kept)" ;;
        moving) echo "unregistered from $at; registering it at $TARGET did not finish: it may be partly registered at $TARGET (check both $at and $TARGET under Settings → Actions → Runners)" ;;
        moving-listed) echo "still listed at $at ($by_hand); registering it at $TARGET did not finish: it may be partly registered at $TARGET (check both $at and $TARGET under Settings → Actions → Runners)" ;;
        moving-stale) echo "not listed at $at (a stale registration); registering it at $TARGET did not finish: it may be partly registered at $TARGET (check $TARGET under Settings → Actions → Runners)" ;;
        configuring) echo "registered at $TARGET, but its LaunchAgent setup did not finish: run this script again" ;;
        configuring-listed) echo "registered at $TARGET, but its LaunchAgent setup did not finish: run this script again; still listed at $at too ($by_hand)" ;;
        moved) echo "moved from $at to $TARGET; not running until $CI_USER logs in again" ;;
        moved-listed) echo "registered at $TARGET, not running until $CI_USER logs in again; still listed at $at too ($by_hand)" ;;
        registering) echo "stopped while being registered at $TARGET: it may be partly registered there" ;;
        registered) echo "registered at $TARGET; not running until $CI_USER logs in again" ;;
        deleting)
            if [ -n "$old" ]; then
                echo "unregistered from $old; its folder is not (fully) deleted"
            else
                echo "was not registered; its folder is not (fully) deleted"
            fi
            ;;
        deleting-listed) echo "still listed at $at ($by_hand); its local registration is dropped, its folder not (fully) deleted" ;;
        removed)
            if [ -n "$old" ]; then
                echo "unregistered from $old, folder deleted"
            else
                echo "was not registered, folder deleted"
            fi
            ;;
        removed-listed) echo "folder deleted, still listed at $at ($by_hand)" ;;
        left) echo "left registered to $at: running a job there, or its state could not be read (run again with the same --move arguments when it is idle)" ;;
        *) echo "$state" ;;
        esac
    done <<<"$RUNNERS"
}

# The runner folders in ci's home, one per line.
runner_dirs() {
    sudo find "$1" -mindepth 1 -maxdepth 1 -type d -name 'actions-runner-*'
}

# remove_trim_daemon [home]: unloads and deletes the cache trim daemon (and
# its script under ci's home, when the home is known).
remove_trim_daemon() {
    local home=${1:-}
    sudo launchctl bootout "system/$TRIM_LABEL" 2>/dev/null || true
    sudo rm -f "$TRIM_PLIST"
    if [ -n "$home" ]; then
        sudo rm -f "$home/bin/trim-ci-caches.sh"
    fi
}

# install_trim_daemon <home>: a daily LaunchDaemon, run as ci, that trims the
# shared Go and golangci-lint caches (nothing else ever does, and they fill
# the disk). The script is copied under ci's home so the daemon does not
# depend on this checkout.
install_trim_daemon() {
    local home=$1 here script tmp
    here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
    script="$home/bin/trim-ci-caches.sh"
    step "installing the daily cache trim ($TRIM_PLIST)"
    as_ci mkdir -p "$home/bin"
    as_ci tee "$script" <"$here/trim-ci-caches.sh" >/dev/null
    as_ci chmod 755 "$script"
    tmp=$(mktemp)
    cat >"$tmp" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>$TRIM_LABEL</string>
    <key>UserName</key><string>$CI_USER</string>
    <key>ProgramArguments</key><array><string>/bin/bash</string><string>$script</string></array>
    <key>EnvironmentVariables</key><dict><key>HOME</key><string>$home</string></dict>
    <key>StartInterval</key><integer>3600</integer>
    <key>Nice</key><integer>10</integer>
    <key>LowPriorityIO</key><true/>
    <key>ProcessType</key><string>Background</string>
    <key>StandardErrorPath</key><string>$home/Library/Logs/ci-cache-trim.err</string>
</dict>
</plist>
PLIST
    if ! plutil -lint -s "$tmp"; then
        rm -f "$tmp"
        die "the cache trim plist is invalid"
    fi
    sudo launchctl bootout "system/$TRIM_LABEL" 2>/dev/null || true
    # bootout is asynchronous: wait until the old job is gone.
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        launchctl print "system/$TRIM_LABEL" >/dev/null 2>&1 || break
        sleep 0.5
    done
    sudo install -m 644 -o root -g wheel "$tmp" "$TRIM_PLIST"
    rm -f "$tmp"
    sudo launchctl enable "system/$TRIM_LABEL"
    sudo launchctl bootstrap system "$TRIM_PLIST"
    echo "   trims the Go and golangci-lint caches once a day, between jobs; log: $home/Library/Logs/ci-cache-trim.log"
}

uninstall() {
    local home uid dir action old
    home=$(ci_home)
    if [ -z "$home" ]; then
        remove_trim_daemon
        die "no user $CI_USER"
    fi
    PLAN=""
    while IFS= read -r dir; do
        [ -n "$dir" ] || continue
        PLAN="${PLAN}remove|$dir|$(registered_target "$dir")|"$'\n'
    done <<<"$(runner_dirs "$home")"
    preflight
    remove_trim_daemon "$home"
    uid=$(id -u "$CI_USER")
    trap runners_failed EXIT
    while IFS='|' read -r action dir old _; do
        if [ "$action" = remove ]; then
            remove_runner "$uid" "$dir"
        fi
    done <<<"$PLAN"
    trap - EXIT
    remove_trim_daemon
    echo
    say_runners ""
    echo "Runners removed. The $CI_USER user and its caches are still there; to delete them:"
    echo "  sudo sysadminctl -deleteUser $CI_USER"
}

ensure_user() {
    if ! id "$CI_USER" >/dev/null 2>&1; then
        step "creating the standard user $CI_USER (type its new password when asked)"
        sudo sysadminctl -addUser "$CI_USER" -fullName "Watchtower CI" -password -
    fi
    if dseditgroup -o checkmember -m "$CI_USER" admin >/dev/null 2>&1; then
        die "$CI_USER is an administrator; CI must run as a standard user"
    fi
    if [ -z "$(ci_home)" ] || ! sudo test -d "$(ci_home)"; then
        sudo createhomedir -c -u "$CI_USER" >/dev/null
    fi
}

# Jobs run your branches' code as ci: your own files must be out of its reach.
check_owner_home() {
    local mode
    mode=$(stat -f %Lp "$HOME")
    if [ $((8#$mode & 8#077)) -ne 0 ]; then
        if [ "$ALLOW_OPEN_HOME" -eq 1 ]; then
            echo "warning: $HOME is mode $mode; the $CI_USER user can read parts of it"
        else
            die "$HOME is mode $mode, so the $CI_USER user can read parts of it (your
~/.config/watchtower, the live database). Close it and run again:
  chmod 700 \"\$HOME\"
or pass --allow-open-home to go ahead anyway."
        fi
    fi
}

# The runners' PATH is Homebrew's bin plus the system's (see install), so the
# tools are checked there, not on your PATH.
ensure_tools() {
    command -v brew >/dev/null || die "Homebrew is required (swiftlint comes from it)"
    local brew_bin tool
    brew_bin="$(brew --prefix)/bin"
    # swiftlint: Swift Lint. jq: make test-scripts (macOS 15+ has /usr/bin/jq).
    for tool in swiftlint jq; do
        if [ ! -x "$brew_bin/$tool" ] && [ ! -x "/usr/bin/$tool" ]; then
            step "installing $tool (Homebrew, as you: $CI_USER cannot write there)"
            brew install "$tool"
        fi
    done
    [ -d "$XCODE_APP/Contents/Developer" ] || die "no Xcode at $XCODE_APP (see --xcode)"
    step "accepting the Xcode license and installing its first-launch packages"
    sudo env DEVELOPER_DIR="$XCODE_APP/Contents/Developer" xcodebuild -license accept
    sudo env DEVELOPER_DIR="$XCODE_APP/Contents/Developer" xcodebuild -runFirstLaunch
    # The cloud runs Xcode 26.4.1; a different Swift here makes Mac-only failures.
    echo "   the runners use $(DEVELOPER_DIR="$XCODE_APP/Contents/Developer" xcodebuild -version | head -1) (the cloud: Xcode 26.4.1)"
}

# gh can mint the organization's runner tokens (the admin:org scope), checked
# before anything changes on this Mac.
check_org_access() {
    [ -n "$ORG" ] || return 0
    if ! gh api "orgs/$ORG/actions/runners?per_page=1" >/dev/null 2>&1; then
        die "gh cannot manage $ORG's runners: sign in as an organization admin and add the scope:
  gh auth refresh -h github.com -s admin:org"
    fi
}

# resolve_fork_repo: the repository require_fork_approval sets, into
# FORK_REPO — the target itself when it is a repository (given or read off
# the runners); for an organization, --repo, or the default repository when
# the organization is its owner. Another organization without --repo stops:
# the script cannot guess which public repository's forks must wait.
resolve_fork_repo() {
    case "$TARGET" in
    */*) FORK_REPO=$TARGET ;;
    *)
        if [ "$REPO_SET" -eq 1 ] || same_target "${REPO%%/*}" "$TARGET"; then
            FORK_REPO=$REPO
        else
            die "the runners go to organization $TARGET: name its public repository whose fork PRs must wait for approval with --repo $TARGET/NAME"
        fi
        ;;
    esac
}

# Fork PRs could ask for the self-hosted runners in their own ci.yml (the
# picker cannot stop that): make every outside contributor's workflow wait
# for an approval. Set on FORK_REPO (the public one) and, for organization
# runners, on the organization too (GitHub has the same setting there).
require_fork_approval() {
    step "requiring approval for every outside contributor's fork PR workflow"
    if ! gh api -X PUT "repos/$FORK_REPO/actions/permissions/fork-pr-contributor-approval" \
        -f approval_policy=all_external_contributors >/dev/null; then
        die "could not set the fork PR approval policy on $FORK_REPO; set it by hand (README.md, step 6) and run again"
    fi
    [ -n "$ORG" ] || return 0
    if ! gh api -X PUT "orgs/$ORG/actions/permissions/fork-pr-contributor-approval" \
        -f approval_policy=all_external_contributors >/dev/null; then
        echo "warning: could not set $ORG's own fork PR approval policy ($FORK_REPO's is set);"
        echo "   set it under Organization settings → Actions → General (README.md \"Organization runners\")"
    fi
}

# check_runner_group: with --runnergroup, the group must exist in ORG.
check_runner_group() {
    [ -n "$RUNNER_GROUP" ] || return 0
    local names
    names=$(gh api --paginate "orgs/$ORG/actions/runner-groups?per_page=100" \
        --jq '.runner_groups[].name') ||
        die "could not list $ORG's runner groups; no runner was changed"
    grep -qxF -- "$RUNNER_GROUP" <<<"$names" ||
        die "$ORG has no runner group named $RUNNER_GROUP (create it under Organization settings → Actions → Runner groups); no runner was changed"
}

# infer_target <home>: with neither --org nor --repo, the runners stay where
# they are registered (all in one place, or the script stops); with nothing
# registered yet, the default repository.
infer_target() {
    local home=$1 entry t found=""
    [ -z "$TARGET" ] || return 0
    if [ -n "$home" ]; then
        for entry in $INSTANCES; do
            t=$(registered_target "$home/actions-runner-${entry%%:*}")
            [ -n "$t" ] || continue
            if [ -z "$found" ]; then
                found=$t
            elif ! same_target "$t" "$found"; then
                die "the runners are registered to both $found and $t; say where they belong with --org ORG or --repo OWNER/NAME, and --move"
            fi
        done
    fi
    TARGET=${found:-$REPO}
    case "$TARGET" in
    */*) ;;
    *) ORG=$TARGET ;;
    esac
    [ -z "$found" ] || echo "   the runners stay registered to $TARGET (--org or --repo with --move moves them)"
}

# plan_runners <home>: what this run does with each runner folder, into PLAN:
#   remove   a folder INSTANCES no longer lists
#   register not registered yet
#   keep     registered to TARGET
#   move     registered elsewhere, and --move given
#   stay     registered elsewhere, no --move: left there
#   foreign  .runner names no github.com organization or repository: left as is
plan_runners() {
    local home=$1 dir entry current action fresh="" stays=""
    PLAN=""
    while IFS= read -r dir; do
        [ -n "$dir" ] || continue
        case " $INSTANCES " in
        *" ${dir##*/actions-runner-}:"*) continue ;;
        esac
        PLAN="${PLAN}remove|$dir|$(registered_target "$dir")|"$'\n'
    done <<<"$(runner_dirs "$home")"
    for entry in $INSTANCES; do
        dir="$home/actions-runner-${entry%%:*}"
        current=""
        if ! sudo test -f "$dir/.runner"; then
            action=register
        else
            current=$(registered_target "$dir")
            if [ -z "$current" ]; then
                action=foreign
            elif same_target "$current" "$TARGET"; then
                action=keep
            elif [ "$MOVE" -eq 1 ]; then
                action=move
            else
                action=stay
            fi
        fi
        PLAN="${PLAN}$action|$dir|$current|${entry#*:}"$'\n'
        case "$action" in
        register) fresh=$dir ;;
        stay) stays=$current ;;
        esac
    done
    # A new folder registered to TARGET next to runners left elsewhere would
    # split them, and the next plain run refuses a split.
    if [ -n "$fresh" ] && [ -n "$stays" ]; then
        die "the runners are registered to $stays, and ${fresh##*/} would be registered to $TARGET, splitting them; move them all with --move, or leave out --org/--repo to keep them at $stays; no runner was changed"
    fi
}

# preflight: gets every token PLAN needs — a remove token for each place a
# runner leaves, the registration token for TARGET — and checks the runner
# group, before anything changes. Any failure stops the script.
preflight() {
    local action dir old need_reg=0
    while IFS='|' read -r action dir old _; do
        case "$action" in
        register | move) need_reg=1 ;;
        esac
        case "$action" in
        remove | move) [ -z "$old" ] || need_token remove-token "$old" ;;
        esac
    done <<<"$PLAN"
    if [ "$need_reg" -eq 1 ]; then
        check_runner_group
        need_token registration-token "$TARGET"
    fi
}


# split_targets <home>: succeeds when the runner folders are registered to
# more than one target (what a plain run refuses).
split_targets() {
    local entry t first=""
    for entry in $INSTANCES; do
        t=$(registered_target "$1/actions-runner-${entry%%:*}") || return 1
        [ -n "$t" ] || continue
        if [ -z "$first" ]; then
            first=$t
        elif ! same_target "$t" "$first"; then
            return 0
        fi
    done
    return 1
}

# runner_fields <dir>: sets RF_NAME (agentName, a string) and RF_ID (agentId,
# a number) from the folder's .runner (the runner's RunnerSettings, camelCase
# JSON), read with one jq call whatever the line layout; each is empty when
# the file or the field is absent. Fails (returns 1, both empty) when the
# file is not exactly one JSON object, a field has the wrong type, or the
# name holds a control character (a "\n" would not survive `$(...)`):
# callers then leave the runner alone.
runner_fields() {
    local raw out
    RF_NAME="" RF_ID=""
    sudo test -f "$1/.runner" || return 0
    raw=$(sudo cat "$1/.runner") || return 1
    raw=${raw#$'\357\273\277'}
    out=$(printf '%s' "$raw" | tr -d '\r' | jq -rs '
        if length != 1 or (.[0] | type) != "object" then error("not exactly one object")
        else .[0] as $o
        | (if $o | has("agentName") then
              (if ($o.agentName | type) == "string" and ($o.agentName | explode | any(. < 32 or . == 127) | not) then $o.agentName else error("bad name") end)
           else "" end) as $n
        | (if $o | has("agentId") then
              (if ($o.agentId | type) == "number" then $o.agentId | tostring else error("agentId is not a number") end)
           else "" end) as $i
        | $n + "\t" + $i end' 2>/dev/null) || return 1
    RF_NAME=${out%%$'\t'*}
    RF_ID=${out#*$'\t'}
}

# runner_idle <target> <dir>: asks GitHub about the registration in <dir> at
# <target>, by the name and id its .runner records (agentName, agentId; the
# folder's wt-mac-<name> when it records no name), and sets IDLE_NAME to that
# name. GitHub has no runner rename, so a registration is listed under the
# name it was registered with. Returns
#   0  GitHub lists that registration (the one runner of the name with the
#      recorded id; with no id recorded, the one runner of the name), not
#      running a job
#   2  GitHub answered (a complete list) and lists no runner of that name
#      there, so none with that id either: a stale registration, nothing there
#      to wait for
#   1  anything else: busy, a failed call, an unexpected or truncated answer,
#      runners of the name but none with the recorded id, several of the name,
#      a .runner whose name or id is not plain
runner_idle() {
    local dir=$2 name id path body state
    IDLE_NAME=""
    runner_fields "$dir" || return 1
    name=$RF_NAME id=$RF_ID
    [ -n "$name" ] || name="wt-mac-${dir##*/actions-runner-}"
    IDLE_NAME=$name
    case "$name" in
    *[!A-Za-z0-9._-]*) return 1 ;;
    esac
    case "$id" in
    *[!0-9]*) return 1 ;;
    esac
    case "$1" in
    */*) path="repos/$1/actions/runners" ;;
    *) path="orgs/$1/actions/runners" ;;
    esac
    body=$(gh api "$path?name=$name&per_page=100" 2>/dev/null) || return 1
    state=$(jq -r --arg n "$name" --arg id "$id" '
        if type == "object" and (.total_count | type) == "number" and (.runners | type) == "array"
            and .total_count == (.runners | length) and all(.runners[]; (.name | type) == "string")
        then .runners else error("not a complete runner list") end
        | [.[] | select(.name == $n)] as $m
        | if ($m | length) == 0 then
              (if length < 100 then "absent" else error("full page, no such runner") end)
          else
              (if $id == "" then $m else [$m[] | select(.id == ($id | tonumber))] end) as $own
              | if ($own | length) == 1 then
                    ($own[0].busy | if type == "boolean" then (if . then "busy" else "idle" end) else error("no busy flag") end)
                else error("not exactly one runner of this registration") end
          end' <<<"$body" 2>/dev/null) || return 1
    case "$state" in
    idle) return 0 ;;
    absent) return 2 ;;
    esac
    return 1
}

# The runner reads PATH from .path and extra variables from .env at start.
write_runner_env() {
    local dir=$1 path=$2
    printf '%s\n' "$path" | as_ci tee "$dir/.path" >/dev/null
    printf 'LANG=en_US.UTF-8\nDEVELOPER_DIR=%s\n' "$XCODE_APP/Contents/Developer" |
        as_ci tee "$dir/.env" >/dev/null
}

download_runner() {
    local home=$1 tarball
    tarball="$home/actions-runner-osx-arm64-$RUNNER_VERSION.tar.gz"
    if ! as_ci test -f "$tarball"; then
        step "downloading actions/runner $RUNNER_VERSION" >&2
        as_ci curl -fsSL -o "$tarball.part" "$RUNNER_URL" || die "downloading the runner failed"
        as_ci mv "$tarball.part" "$tarball" || die "could not save the runner download"
    fi
    if ! as_ci shasum -a 256 "$tarball" | grep -q "^$RUNNER_SHA256 "; then
        as_ci rm -f "$tarball"
        die "the runner download does not match its checksum (deleted; run again)"
    fi
    echo "$tarball"
}

# register_runner <dir> <name> <label> <tarball>: registers one runner folder
# to TARGET with the token preflight got.
register_runner() {
    local dir=$1 name=$2 label=$3 tarball=$4 token
    local -a group=()
    [ -z "$RUNNER_GROUP" ] || group=(--runnergroup "$RUNNER_GROUP")
    step "registering wt-mac-$name ($label) to $TARGET"
    as_ci mkdir -p "$dir"
    # A folder kept from an earlier registration has the runner already
    # (possibly self-updated past RUNNER_VERSION).
    as_ci test -f "$dir/config.sh" || as_ci tar xzf "$tarball" -C "$dir"
    token=$(cached_token registration-token "$TARGET")
    [ -n "$token" ] || die "no registration token for $TARGET"
    runner_config "$dir" "$token" --unattended --replace \
        --url "https://github.com/$TARGET" --name "wt-mac-$name" \
        --labels "$label" --work _work ${group[@]+"${group[@]}"} ||
        die "registering wt-mac-$name to $TARGET failed"
}

# configure_runner <dir> <name> <runner path>: environment and Aqua LaunchAgent.
configure_runner() {
    local dir=$1 name=$2 runner_path=$3 plist
    write_runner_env "$dir" "$runner_path"
    as_ci test -f "$dir/.service" || in_dir_as_ci "$dir" ./svc.sh install >/dev/null
    plist=$(service_plist "$dir")
    [ -n "$plist" ] || die "svc.sh left no LaunchAgent for wt-mac-$name"
    aqua_agent "$plist"
    echo "   wt-mac-$name: loaded at $CI_USER's login, in its Aqua session"
}

# runners_failed: the EXIT trap while the runners change. On a failure it
# says what the run did to each runner (say_runners) and how to finish.
runners_failed() {
    local rc=$?
    [ "$rc" -ne 0 ] || return 0
    {
        echo
        echo "setup-mac-runner: stopped while changing the runners (exit $rc)."
        say_runners "  "
        if ! runners_changed; then
            echo "  No runner was unregistered or registered."
        fi
        if [ "$UNINSTALL" -eq 1 ]; then
            echo "  To finish: fix the cause and run this script with --uninstall again."
        else
            echo "  To restore: fix the cause and run this script again with the same arguments"
            echo "  (it registers what is unregistered), then log $CI_USER out (while no job runs)"
            echo "  and in again: its login starts the runners."
        fi
    } >&2
}

# apply_runners <uid> <tarball> <runner path>: carries PLAN out. A move is
# one runner at a time (unregister, then register again), so a failure part
# way leaves at most one runner unregistered; runners already moved are
# registered but stopped until ci logs in again (runners_failed says which).
# A runner running a job is not moved. Each runner's state goes into RUNNERS
# before and after each step that changes it.
apply_runners() {
    local uid=$1 tarball=$2 runner_path=$3 action dir old label name idle mode down as configured
    trap runners_failed EXIT
    while IFS='|' read -r action dir old label; do
        if [ "$action" = remove ]; then
            remove_runner "$uid" "$dir"
        fi
    done <<<"$PLAN"
    while IFS='|' read -r action dir old label; do
        name=${dir##*/actions-runner-}
        configured=0
        case "$action" in
        '' | remove) continue ;;
        move)
            idle=0
            mode=""
            runner_idle "$old" "$dir" || idle=$?
            as=""
            [ -z "$IDLE_NAME" ] || [ "$IDLE_NAME" = "wt-mac-$name" ] || as=" (registered there as $IDLE_NAME)"
            if [ "$idle" -eq 1 ]; then
                echo "   wt-mac-$name$as: running a job at $old, or its state could not be read there; left registered to $old (run again with the same --move arguments when it is idle)"
                set_runner "wt-mac-$name" "$old" left
            else
                down=down
                if [ "$idle" -eq 2 ]; then
                    echo "   wt-mac-$name$as: GitHub lists no such runner at $old; registering this folder to $TARGET"
                    mode=local
                    down=down-stale
                fi
                step "moving wt-mac-$name from $old to $TARGET"
                set_runner "wt-mac-$name" "$old" unregistering
                unregister_runner "$uid" "$dir" "$mode"
                [ "$UNREG_TOLD" -eq 1 ] || down=down-listed
                set_runner "wt-mac-$name" "$old" "$down" "$UNREG_REG"
                case "$down" in
                down) set_runner "wt-mac-$name" "$old" moving ;;
                down-listed) set_runner "wt-mac-$name" "$old" moving-listed ;;
                down-stale) set_runner "wt-mac-$name" "$old" moving-stale ;;
                esac
                register_runner "$dir" "$name" "$label" "$tarball"
                if [ "$down" = down-listed ]; then
                    set_runner "wt-mac-$name" "$old" configuring-listed
                    configure_runner "$dir" "$name" "$runner_path"
                    set_runner "wt-mac-$name" "$old" moved-listed
                else
                    set_runner "wt-mac-$name" "$old" configuring
                    configure_runner "$dir" "$name" "$runner_path"
                    set_runner "wt-mac-$name" "$old" moved
                fi
                configured=1
            fi
            ;;
        register)
            set_runner "wt-mac-$name" "" registering
            register_runner "$dir" "$name" "$label" "$tarball"
            set_runner "wt-mac-$name" "" configuring
            configure_runner "$dir" "$name" "$runner_path"
            set_runner "wt-mac-$name" "" registered
            configured=1
            ;;
        stay) echo "   wt-mac-$name: registered to $old, left there (to move it to $TARGET: --move)" ;;
        foreign) echo "   wt-mac-$name: no github.com URL in its .runner; left as it is" ;;
        esac
        [ "$configured" -eq 1 ] || configure_runner "$dir" "$name" "$runner_path"
    done <<<"$PLAN"
    trap - EXIT
}

install() {
    local home="" uid brew_prefix runner_path tarball
    check_owner_home
    # With the ci user there, everything that can fail on GitHub's side is
    # checked before this Mac or GitHub's settings change.
    if id "$CI_USER" >/dev/null 2>&1; then
        home=$(ci_home)
        [ -n "$home" ] && sudo test -d "$home" || home=""
    fi
    infer_target "$home"
    resolve_fork_repo
    check_org_access
    if [ -n "$home" ]; then
        plan_runners "$home"
        preflight
    else
        # A first install: the destination is checked before anything is
        # provisioned; the full plan and tokens follow right before the
        # runners change.
        check_runner_group
        need_token registration-token "$TARGET"
    fi
    require_fork_approval
    ensure_user
    ensure_tools
    [ -n "$home" ] || home=$(ci_home)

    uid=$(id -u "$CI_USER")
    brew_prefix=$(brew --prefix)
    runner_path="$brew_prefix/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
    tarball=$(download_runner "$home")
    # The steps above may take longer than a token's hour: plan and get the
    # tokens again right before the runners change.
    TOKENS=""
    plan_runners "$home"
    preflight
    apply_runners "$uid" "$tarball" "$runner_path"

    install_trim_daemon "$home"

    echo
    if ! gui_session "$uid"; then
        echo "Runners installed. They start when $CI_USER logs in."
    elif runners_in moved moved-listed registered; then
        echo "Runners installed. Those this run registered (below) are not running (their"
        echo "LaunchAgents stopped or new); the others still run as $CI_USER's last login"
        echo "loaded them. Log $CI_USER out (while no job runs) and in again: its login starts them all."
    else
        echo "Runners installed. $CI_USER is logged in, so the runners still run as its last"
        echo "login loaded them: log $CI_USER out (while no job runs) and in again to apply this run."
    fi
    if [ -n "$RUNNERS" ]; then
        echo
        say_runners ""
    fi
    if runners_in left && split_targets "$home"; then
        echo "The runners are now registered to two targets. A run with no --org/--repo refuses"
        echo "to continue while they are split; a run naming the target needs --move to finish"
        echo "the move: run it again with the same --move arguments when they are idle."
    fi
    echo "Log in as $CI_USER with Fast User Switching, then switch back to your account"
    echo "without logging out of $CI_USER."
    echo "Keep the Mac awake on power while it serves CI:  sudo pmset -c sleep 0"
    echo "The rest of the checklist (the RUNNER_STATUS_TOKEN secret) is in scripts/ci-runner/README.md."
}

main() {
    parse_args "$@"
    validate_args
    check_platform
    sudo -v || die "sudo is required"
    if [ "$UNINSTALL" -eq 1 ]; then
        uninstall
    else
        install
    fi
}

# SETUP_MAC_RUNNER_LIB=1: only define the functions (scripts/tests source it).
if [ "${SETUP_MAC_RUNNER_LIB:-0}" != 1 ]; then
    main "$@"
fi
