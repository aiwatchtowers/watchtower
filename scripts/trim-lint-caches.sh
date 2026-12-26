#!/bin/bash
# Trims the Go lint caches (.build/go-lint, see lint-go.sh) of every checkout of
# this repository: the main one and all its worktrees. Meant to run a few times
# a day, by hand or from an automation (#3685): each lint of changed code adds
# up to gigabytes, and go itself drops only what was unused for five days.
#
# It removes cache entries (`<hash>-a` and `<hash>-d` in the two-hex-digit
# folders; a `-d` is a directory for a cached executable) unused for over a
# day, by their own time, which go refreshes when it uses them; everything else
# stays. A checkout with a golangci-lint running in it is skipped until the next
# run. An interrupted run leaves a valid cache: the next one goes on where it
# stopped.
#
# It also removes the Swift builds (Watchtower*/.build and the phone's
# DerivedData, gigabytes each, #3701) of worktrees nobody needs them in: the
# work is merged, nothing is uncommitted, the worktree is not locked, no process
# is in it, and the build itself was not touched for a day. The main checkout's
# builds stay, and so does every build/ folder: it may hold a release.
#
# Usage: scripts/trim-lint-caches.sh [--dry-run]
# macOS only: it finds the running lints with pgrep and lsof. gh is optional:
# without it a squash-merged worktree counts as not merged.
set -euo pipefail

# An automation's PATH may lack the folders of lsof and gh.
PATH="$PATH:/usr/bin:/usr/sbin:/opt/homebrew/bin:/usr/local/bin"
ROOT="$(cd "$(dirname "$0")/.." && pwd -P)"
DRY_RUN=0
case "${1:-}" in
"") ;;
--dry-run) DRY_RUN=1 ;;
*)
    echo "usage: $0 [--dry-run]" >&2
    exit 2
    ;;
esac

# lint_dirs: the working folder of every running golangci-lint, one per line.
# Fails unless it can name the folder of every one of them.
lint_dirs() {
    local pids dirs
    # pgrep exits 1 when nothing matched, more on an error.
    pids=$(pgrep -U "$(id -u)" -x golangci-lint) || { [ $? -eq 1 ] && return 0 || return 1; }
    dirs=$(lsof -a -d cwd -Fn -p "$(paste -sd, - <<<"$pids")" 2>/dev/null | sed -n 's/^n//p') || true
    [ "$(grep -c . <<<"$dirs")" -eq "$(grep -c . <<<"$pids")" ] || return 1
    # Without a UTF-8 locale lsof writes other letters as \xNN: no path to compare.
    case "$dirs" in *\\x*) return 1 ;; esac
    printf '%s\n' "$dirs"
}

# One cutoff for the whole run: an entry that turns a day old meanwhile waits
# for the next run, and is no failed removal of this one.
cutoff=$(mktemp "${TMPDIR:-/tmp}/trim-lint-caches.XXXXXXXX")
trap 'rm -f -- "$cutoff"' EXIT
perl -e 'my $t = time - 86400; utime($t, $t, $ARGV[0]) or die "utime: $!\n"' "$cutoff"

# old_entries <cache> <find action...>: the action runs on each unused entry.
old_entries() {
    local cache=$1
    shift
    find "$cache" -mindepth 2 -maxdepth 2 -path '*/[0-9a-f][0-9a-f]/*-[ad]' ! -newer "$cutoff" "$@"
}

# size_mb <dir>: 0 for a folder that is gone.
size_mb() { { du -sk "$1" 2>/dev/null || true; } | awk '{kb = $1} END {print int(kb / 1024)}'; }

# checkouts: one path per line; a worktree inside another checkout's folder is
# listed on its own, so a lint there belongs to the deepest match.
checkouts=$(git -C "$ROOT" worktree list --porcelain | sed -n 's/^worktree //p')

# lint_in <checkout>: a lint runs in it, and not in a checkout nested in it.
lint_in() {
    local dir other best
    while IFS= read -r dir; do
        best=""
        while IFS= read -r other; do
            case "$dir/" in
            "$other"/*) [ "${#other}" -le "${#best}" ] || best=$other ;;
            esac
        done <<<"$checkouts"
        [ "$best" != "$1" ] || return 0
    done <<<"$running"
    return 1
}

rc=0
freed=0
while IFS= read -r checkout; do
    cache="$checkout/.build/go-lint"
    [ -d "$cache" ] && [ ! -L "$cache" ] && [ ! -L "$checkout/.build" ] || continue
    # Asked again before each checkout: a lint may have started meanwhile.
    if ! running=$(lint_dirs); then
        echo "skipped $checkout: a lint is running, its folder is unknown"
        continue
    fi
    if lint_in "$checkout"; then
        echo "skipped $checkout: a lint is running"
        continue
    fi
    if [ "$DRY_RUN" -eq 1 ]; then
        echo "$checkout: $({ old_entries "$cache" -print || true; } | wc -l | tr -d ' ') entries to remove of $(size_mb "$cache") MB"
        continue
    fi
    before=$(size_mb "$cache")
    # A lint may still start now. Go refreshes an entry's time when it uses it,
    # and find looks at the time just before it removes a file, so at worst the
    # lint misses an entry and builds it again.
    failed=0
    old_entries "$cache" ! -type d -delete || failed=1
    old_entries "$cache" -type d -exec rm -rf -- {} + || failed=1
    # find on macOS exits 0 even when a removal failed: look at what is left.
    [ -z "$(old_entries "$cache" -print || true)" ] || failed=1
    if [ ! -d "$cache" ]; then
        echo "skipped $checkout: its cache was removed meanwhile"
        continue
    fi
    [ "$failed" -eq 0 ] || rc=1
    after=$(size_mb "$cache")
    freed=$((freed + before - after))
    echo "trimmed $checkout: $before MB -> $after MB"
done <<<"$checkouts"

# --- Swift builds of merged worktrees ---

worktrees=$(git -C "$ROOT" worktree list --porcelain)
main_checkout=$(sed -n '1s/^worktree //p' <<<"$worktrees")
locked=$(awk '/^worktree /{w = substr($0, 10)} /^locked/{print w}' <<<"$worktrees")

# merged_prs: the last commit of each recently merged pull request; a squash
# merge leaves no other trace of it. Asked once, and only when needed.
prs_asked=0
prs=""
merged_prs() {
    [ "$prs_asked" -eq 0 ] || return 0
    prs_asked=1
    prs=$(cd "$ROOT" && gh pr list --state merged --limit 300 --json headRefOid --jq '.[].headRefOid' 2>/dev/null) || {
        prs=""
        echo "GitHub did not answer: worktrees merged by a squash keep their builds this time"
    }
}

# merged <worktree>: its commit is in main, in another feature/* branch (an
# umbrella takes its tasks by a local merge), or is what a merged PR ended with.
merged() {
    local head own refs
    head=$(git -C "$1" rev-parse HEAD) || return 1
    own=$(git -C "$1" symbolic-ref -q HEAD || true)
    refs=$(git -C "$1" for-each-ref --contains "$head" --format='%(refname)' \
        refs/remotes/origin/main refs/heads/main refs/heads/feature/) || return 1
    refs=$(grep -vxF -- "${own:-none}" <<<"$refs" || true)
    [ -z "$refs" ] || return 0
    merged_prs
    grep -qxF -- "$head" <<<"$prs"
}

# occupied <worktree>: a process of this user works in it or names a path in it.
# True as well when the processes cannot be listed.
occupied() {
    local cwds commands
    cwds=$(LC_ALL=en_US.UTF-8 lsof -a -u "$(id -u)" -d cwd -Fn 2>/dev/null | sed -n 's/^n//p') || true
    commands=$(ps -xww -o command=) || return 0
    [ -n "$cwds" ] && [ -n "$commands" ] || return 0
    awk -v w="$1" '$0 == w || index($0, w "/") == 1 {f = 1} END {exit !f}' <<<"$cwds" && return 0
    awk -v w="$1" 'index($0, w "/") || index($0 " ", w " ") {f = 1} END {exit !f}' <<<"$commands"
}

# idle <build>: nothing in its two upper levels, where every build leaves a
# trace, is younger than a day.
idle() {
    local fresh
    fresh=$(find "$1" -maxdepth 2 -newer "$cutoff" -print -quit) && [ -z "$fresh" ]
}

while IFS= read -r checkout; do
    [ "$checkout" != "$main_checkout" ] && [ -d "$checkout" ] || continue
    gitdir=$(git -C "$checkout" rev-parse --absolute-git-dir 2>/dev/null) || continue
    # A build is first moved here, out of the checkout, then removed: a run that
    # stops half way never leaves half a build for the next one to trip over.
    trash="$gitdir/trimmed-builds"
    if [ "$DRY_RUN" -eq 0 ] && [ -d "$trash" ]; then rm -rf -- "$trash" || rc=1; fi

    builds=()
    for build in "$checkout"/Watchtower*/.build "$checkout"/WatchtowerMobile/DerivedData; do
        [ -d "$build" ] && [ ! -L "$build" ] && [ ! -L "$(dirname "$build")" ] || continue
        if idle "$build"; then builds+=("$build"); fi
    done
    [ "${#builds[@]}" -gt 0 ] || continue
    ! grep -qxF -- "$checkout" <<<"$locked" || continue
    changes=$(GIT_OPTIONAL_LOCKS=0 git -C "$checkout" status --porcelain 2>/dev/null) || continue
    [ -z "$changes" ] && merged "$checkout" || continue
    if occupied "$checkout"; then
        echo "kept the builds of $checkout: a process is in it"
        continue
    fi
    for build in "${builds[@]}"; do
        size=$(size_mb "$build")
        if [ "$DRY_RUN" -eq 1 ]; then
            echo "$build: a build of $size MB to remove"
            continue
        fi
        if mkdir -p "$trash" && mv -- "$build" "$trash/$(basename "$(dirname "$build")")-$(basename "$build")" &&
            rm -rf -- "$trash"; then
            freed=$((freed + size))
            echo "removed $build: $size MB"
        else
            rc=1
        fi
    done
done <<<"$checkouts"

# du counts blocks shared with another build's copy in full.
[ "$DRY_RUN" -eq 1 ] || echo "freed up to $freed MB"
[ "$rc" -eq 0 ] || echo "trim-lint-caches: something could not be removed" >&2
exit "$rc"
