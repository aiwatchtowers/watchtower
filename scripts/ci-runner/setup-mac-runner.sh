#!/bin/bash
# Sets up the owner's Mac as Watchtower's self-hosted CI (see README.md next
# to this file): a standard macOS user `ci` and six GitHub Actions runners
# under it, each a LaunchAgent that ci's login loads into its Aqua session —
#
#   ~ci/actions-runner-swift      label wt-swift    (Swift Test)
#   ~ci/actions-runner-general-N  label wt-general  (every other job), N = 1..5
#
# .github/workflows/ci.yml sends jobs here only while these runners are online
# (scripts/ci-pick-runner.sh); otherwise CI runs on GitHub-hosted runners.
#
# Run it as yourself (not root) with `gh` signed in as a repository admin (an
# organization admin with the admin:org scope for --org); it asks for your
# sudo password. Safe to run again: it creates what is missing,
# rewrites each runner's PATH, environment and LaunchAgent, and removes every
# other actions-runner-* folder in ci's home (ci serves these runners only).
# It also installs a LaunchDaemon (as ci) that trims ci's Go and
# golangci-lint caches once a day, while no job runs (trim-ci-caches.sh, README.md "Cache trim").
# It never starts a runner: ci's login does, so after a run that changed
# anything, log ci out (while no job runs) and in again.
#
# Usage: scripts/ci-runner/setup-mac-runner.sh [--uninstall] [--repo OWNER/NAME]
#            [--org ORG [--runnergroup GROUP]]
#            [--xcode /Applications/Xcode.app] [--allow-open-home]
#
#   --uninstall        stop, unregister and delete the runners and the
#                      cache trim daemon and script (the ci user and its caches stay; the script prints how to
#                      remove the user)
#   --repo             repository the runners serve (default aiwatchtowers/watchtower);
#                      with --org, only the public repository whose fork PR
#                      approval policy the script sets
#   --org              register the runners at organization level instead, so
#                      every repository the organization's runner group allows
#                      can use them (README.md "Organization runners"). Runners
#                      an earlier run registered elsewhere (to a repository, or
#                      another organization) are unregistered there and
#                      registered again in the same folders, keeping their _work
#   --runnergroup      with --org: the runner group to join (default: the
#                      organization's Default group); applies when a runner is
#                      registered, an already registered one stays in its group
#   --xcode            the Xcode the jobs use, through DEVELOPER_DIR (default
#                      /Applications/Xcode.app); your own xcode-select stays
#   --allow-open-home  go ahead although your home folder is readable by
#                      other users (by default the script stops: the ci user
#                      could read your ~/.config/watchtower and the live database)
#
# Compatible with bash 3.2 (macOS).
set -euo pipefail

REPO="aiwatchtowers/watchtower"
ORG=""
RUNNER_GROUP=""
CI_USER="ci"
XCODE_APP="/Applications/Xcode.app"
ALLOW_OPEN_HOME=0
UNINSTALL=0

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

while [ $# -gt 0 ]; do
    case "$1" in
    --uninstall) UNINSTALL=1 ;;
    --repo)
        [ $# -ge 2 ] || die "--repo needs a value"
        REPO=$2
        shift
        ;;
    --org)
        [ $# -ge 2 ] || die "--org needs a value"
        ORG=$2
        shift
        ;;
    --runnergroup)
        [ $# -ge 2 ] || die "--runnergroup needs a value"
        RUNNER_GROUP=$2
        shift
        ;;
    --xcode)
        [ $# -ge 2 ] || die "--xcode needs a value"
        XCODE_APP=$2
        shift
        ;;
    --allow-open-home) ALLOW_OPEN_HOME=1 ;;
    -h | --help)
        sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'
        exit 0
        ;;
    *) die "unknown argument: $1 (see --help)" ;;
    esac
    shift
done

case "$REPO" in
*/*/* | /* | */ | *[!A-Za-z0-9._/-]*) die "--repo must be OWNER/NAME, not $REPO" ;;
*/*) ;;
*) die "--repo must be OWNER/NAME, not $REPO" ;;
esac
case "$ORG" in
*[!A-Za-z0-9-]*) die "--org must be an organization name, not $ORG" ;;
esac
[ -z "$RUNNER_GROUP" ] || [ -n "$ORG" ] || die "--runnergroup needs --org (runner groups are organization-level)"

# Where the runners register: an organization (--org) or one repository.
# TARGET is the part of https://github.com/<TARGET> that config.sh takes.
if [ -n "$ORG" ]; then
    TARGET=$ORG
else
    TARGET=$REPO
fi

[ "$(uname -s)" = Darwin ] || die "macOS only"
[ "$(uname -m)" = arm64 ] || die "Apple silicon only (the runner download is osx-arm64)"
[ "$(id -u)" -ne 0 ] || die "run it as yourself, not with sudo"
command -v gh >/dev/null || die "gh is not installed"
gh auth status >/dev/null 2>&1 || die "gh is not signed in (gh auth login)"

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

# runner_token <registration-token|remove-token> [target]: a one-time token
# from GitHub for an organization (no slash) or a repository (OWNER/NAME);
# target defaults to TARGET.
runner_token() {
    local target=${2:-$TARGET}
    case "$target" in
    */*) gh api -X POST "repos/$target/actions/runners/$1" --jq .token ;;
    *) gh api -X POST "orgs/$target/actions/runners/$1" --jq .token ;;
    esac
}

# GitHub owner and repository names are case-insensitive (bash 3.2 has no ${x,,}).
lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }

# registered_target <dir>: the organization or OWNER/NAME a runner folder is
# registered to, from the gitHubUrl its .runner file records (empty when the
# folder is not registered or the URL is not a github.com one).
registered_target() {
    local dir=$1 url
    sudo test -f "$dir/.runner" || return 0
    url=$(sudo cat "$dir/.runner" | tr -d '\r' |
        sed -n 's/.*"gitHubUrl"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -1)
    url=${url%/}
    case "$url" in
    https://github.com/?*) echo "${url#https://github.com/}" ;;
    esac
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
# dropped anyway and the runner is named for removal by hand.
unregister_runner() {
    local uid=$1 dir=$2 name plist target token
    name=${dir##*/actions-runner-}
    plist=$(service_plist "$dir")
    if [ -n "$plist" ]; then
        sudo launchctl bootout "gui/$uid" "$plist" 2>/dev/null || true
        sudo rm -f "$plist" "$dir/.service"
    fi
    sudo test -f "$dir/.runner" || return 0
    target=$(registered_target "$dir")
    if [ -n "$target" ] && token=$(runner_token remove-token "$target") &&
        runner_config "$dir" "$token" remove; then
        return 0
    fi
    echo "   could not unregister wt-mac-$name from ${target:-its repository or organization};"
    echo "   remove it there under Settings → Actions → Runners"
    sudo rm -f "$dir/.runner" "$dir/.credentials" "$dir/.credentials_rsaparams"
}

# remove_runner <uid> <dir>: stops, unregisters and deletes one runner folder.
remove_runner() {
    local uid=$1 dir=$2
    step "removing $dir"
    unregister_runner "$uid" "$dir"
    sudo rm -rf "$dir"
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
    here=$(cd "$(dirname "$0")" && pwd)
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
    local home uid dir
    home=$(ci_home)
    remove_trim_daemon "$home"
    [ -n "$home" ] || die "no user $CI_USER"
    uid=$(id -u "$CI_USER")
    while IFS= read -r dir; do
        [ -n "$dir" ] && remove_runner "$uid" "$dir"
    done <<< "$(runner_dirs "$home")"
    remove_trim_daemon
    echo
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

# Fork PRs could ask for the self-hosted runners in their own ci.yml: make
# every outside contributor's workflow wait for an approval. With --org the
# setting stays per repository: it is set on --repo (the public one).
require_fork_approval() {
    step "requiring approval for every outside contributor's fork PR workflow"
    if ! gh api -X PUT "repos/$REPO/actions/permissions/fork-pr-contributor-approval" \
        -f approval_policy=all_external_contributors >/dev/null; then
        die "could not set the fork PR approval policy; set it by hand (README.md, step 6) and run again"
    fi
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
        as_ci curl -fsSL -o "$tarball.part" "$RUNNER_URL"
        as_ci mv "$tarball.part" "$tarball"
    fi
    if ! as_ci shasum -a 256 "$tarball" | grep -q "^$RUNNER_SHA256 "; then
        as_ci rm -f "$tarball"
        die "the runner download does not match its checksum (deleted; run again)"
    fi
    echo "$tarball"
}

install() {
    check_owner_home
    check_org_access
    require_fork_approval
    ensure_user
    ensure_tools

    local home uid brew_prefix runner_path tarball entry name label dir plist token="" current
    local -a group=()
    [ -z "$RUNNER_GROUP" ] || group=(--runnergroup "$RUNNER_GROUP")
    home=$(ci_home)
    uid=$(id -u "$CI_USER")
    brew_prefix=$(brew --prefix)
    runner_path="$brew_prefix/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
    tarball=$(download_runner "$home")

    # A folder an earlier setup made that INSTANCES no longer lists.
    while IFS= read -r dir; do
        [ -n "$dir" ] || continue
        case " $INSTANCES " in
        *" ${dir##*/actions-runner-}:"*) ;;
        *) remove_runner "$uid" "$dir" ;;
        esac
    done <<< "$(runner_dirs "$home")"

    # A runner registered somewhere else (a repository before --org, or the
    # other way round): unregister it there; the loop below registers it
    # again in the same folder.
    for entry in $INSTANCES; do
        dir="$home/actions-runner-${entry%%:*}"
        as_ci test -f "$dir/.runner" || continue
        current=$(registered_target "$dir")
        if [ -z "$current" ]; then
            echo "   wt-mac-${entry%%:*}: no github.com URL in its .runner; left as it is"
        elif [ "$(lower "$current")" != "$(lower "$TARGET")" ]; then
            step "moving wt-mac-${entry%%:*} from $current to $TARGET"
            unregister_runner "$uid" "$dir"
        fi
    done

    for entry in $INSTANCES; do
        name=${entry%%:*}
        label=${entry#*:}
        dir="$home/actions-runner-$name"
        if ! as_ci test -f "$dir/.runner"; then
            step "registering wt-mac-$name ($label) to $TARGET"
            as_ci mkdir -p "$dir"
            # A folder kept from an earlier registration has the runner
            # already (possibly self-updated past RUNNER_VERSION).
            as_ci test -f "$dir/config.sh" || as_ci tar xzf "$tarball" -C "$dir"
            [ -n "$token" ] || token=$(runner_token registration-token)
            runner_config "$dir" "$token" --unattended --replace \
                --url "https://github.com/$TARGET" --name "wt-mac-$name" \
                --labels "$label" --work _work ${group[@]+"${group[@]}"}
        fi
        write_runner_env "$dir" "$runner_path"
        if ! as_ci test -f "$dir/.service"; then
            in_dir_as_ci "$dir" ./svc.sh install >/dev/null
        fi
        plist=$(service_plist "$dir")
        [ -n "$plist" ] || die "svc.sh left no LaunchAgent for wt-mac-$name"
        aqua_agent "$plist"
        echo "   wt-mac-$name: loaded at $CI_USER's login, in its Aqua session"
    done

    install_trim_daemon "$home"

    echo
    if gui_session "$uid"; then
        echo "Runners installed. $CI_USER is logged in, so the runners still run the old way:"
        echo "log $CI_USER out (while no job runs) and in again; its login starts them."
    else
        echo "Runners installed. They start when $CI_USER logs in."
    fi
    echo "Log in as $CI_USER with Fast User Switching, then switch back to your account"
    echo "without logging out of $CI_USER."
    echo "Keep the Mac awake on power while it serves CI:  sudo pmset -c sleep 0"
    echo "The rest of the checklist (the RUNNER_STATUS_TOKEN secret) is in scripts/ci-runner/README.md."
}

sudo -v || die "sudo is required"
if [ "$UNINSTALL" -eq 1 ]; then
    uninstall
else
    install
fi
