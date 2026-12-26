#!/bin/bash
# scripts/trim-lint-caches.sh removes the lint cache entries unused for over a
# day in every checkout of the repository, except where a lint is running, and
# the Swift builds of merged worktrees nobody uses.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

fixture=$(mktemp -d "${TMPDIR:-/tmp}/watchtower-lint-trim.XXXXXXXX")
fixture=$(cd "$fixture" && pwd -P)
cleanup() {
    chmod -R u+w "$fixture"
    rm -rf -- "$fixture"
}
trap cleanup EXIT

# A repository with one worktree inside the main checkout, as .claude/worktrees
# has them, and one outside; a space in a path is no problem.
main="$fixture/main"
inner="$main/.claude/worktrees/one"
outer="$fixture/other tree"
mkdir -p "$main/scripts" "$fixture/bin"
cp "$ROOT/scripts/trim-lint-caches.sh" "$main/scripts/"
g() { git -C "$main" -c user.name=t -c user.email=t@example.com -c maintenance.auto=false -c gc.auto=0 "$@"; }
g init -q
printf '.build/\nDerivedData/\nbuild/\n/.claude/\n' > "$main/.gitignore"
g add -A
g commit -q -m init
g branch -M main
g worktree add -q --detach "$inner"
g worktree add -q --detach "$outer"

# The running lints: LINT_CWD is the folder of the one lint, empty for none.
cat > "$fixture/bin/pgrep" <<'STUB'
#!/bin/bash
# LINT_VANISH: a folder that goes away while the script is running.
[ ! -d "${LINT_VANISH:-}" ] || mv "$LINT_VANISH" "$LINT_VANISH.gone"
[ -n "${LINT_CWD:-}" ] || exit 1
[ "$LINT_CWD" != broken ] || exit 3
echo 4242
[ "$LINT_CWD" != partial ] || echo 4243
STUB
cat > "$fixture/bin/lsof" <<'STUB'
#!/bin/bash
case " $* " in
*" -p "*) ;;
*) # every process's folder, for the builds
    [ "${PROC_CWD:-}" != broken ] || exit 1
    printf 'p1\nfcwd\nn/\np2\nfcwd\nn%s\n' "${PROC_CWD:-/}"
    exit 0
    ;;
esac
[ "$LINT_CWD" != unknown ] || exit 1
printf 'p4242\nfcwd\nn%s\n' "$LINT_CWD"
STUB
cat > "$fixture/bin/ps" <<'STUB'
#!/bin/bash
[ "${PROC_COMMAND:-}" != broken ] || exit 1
echo "/sbin/launchd"
echo "${PROC_COMMAND:-}"
[ ! -e "${PROC_FILE:-/nonexistent}" ] || cat "$PROC_FILE"
STUB
cat > "$fixture/bin/gh" <<'STUB'
#!/bin/bash
[ "${GH_HEADS:-}" != broken ] || exit 1
echo "${GH_HEADS:-}"
STUB
cat > "$fixture/bin/du" <<'STUB'
#!/bin/bash
# DURING: what happens while the script measures a build in WatchtowerDesktop.
/usr/bin/du "$@"
case "$*" in */in-main/WatchtowerDesktop/.build) eval "${DURING:-}" ;; esac
STUB
cat > "$fixture/bin/mkdir" <<'STUB'
#!/bin/bash
# BEFORE_MOVE: what happens after the last look, before a build is moved.
eval "${BEFORE_MOVE:-}"
exec /bin/mkdir "$@"
STUB
chmod +x "$fixture"/bin/*
trim() { PATH="$fixture/bin:$PATH" LINT_CWD="${LINT_CWD:-}" bash "$main/scripts/trim-lint-caches.sh" "$@"; }

old() { touch -t 202001010000 "$@"; }
seed() { # an unused entry of each kind in every checkout
    local c
    for c in "$main" "$inner" "$outer"; do
        c="$c/.build/go-lint/0a"
        mkdir -p "$c/old-d"
        echo x > "$c/old-a"
        echo x > "$c/data-d"
        echo x > "$c/old-d/tool"
        old "$c/old-a" "$c/data-d" "$c/old-d"
    done
}
gone() ( cd "$1/.build/go-lint/0a" && [ ! -e old-a ] && [ ! -e data-d ] && [ ! -e old-d ] )
kept() ( cd "$1/.build/go-lint/0a" && [ -e old-a ] && [ -e data-d ] && [ -e old-d/tool ] )

seed
trim --dry-run > /dev/null || note_fail "the dry run failed"
for c in "$main" "$inner" "$outer"; do kept "$c" || note_fail "the dry run removed entries of $c"; done
status=0
trim --all > /dev/null 2>&1 || status=$?
[ "$status" -eq 2 ] || note_fail "an unknown argument returned $status"

# Old entries go everywhere. Fresh ones stay, a directory by its own time and
# not by its file's; so does everything that is not a cache entry, however old.
cache="$main/.build/go-lint"
mkdir -p "$cache/ff/new-d" "$cache/fuzz"
for f in ff/new-a ff/new-d/tool trim.txt fuzz/old-a 0a/README; do echo x > "$cache/$f"; done
old "$cache/ff/new-d/tool" "$cache/trim.txt" "$cache/fuzz/old-a" "$cache/0a/README"
trim > /dev/null || note_fail "the trim failed"
for c in "$main" "$inner" "$outer"; do gone "$c" || note_fail "old entries of $c stayed"; done
for f in ff/new-a ff/new-d/tool trim.txt fuzz/old-a 0a/README; do
    [ -e "$cache/$f" ] || note_fail "the trim removed $f"
done
trim > /dev/null || note_fail "a second trim, with nothing to remove, failed"

# A checkout with a lint in it is left alone, the others are not, also when
# the one is inside the other.
seed
LINT_CWD="$inner/internal" trim > /dev/null || note_fail "the trim beside a lint failed"
kept "$inner" || note_fail "the trim ran under a lint"
gone "$main" || note_fail "a lint in a worktree kept the main checkout from being trimmed"
gone "$outer" || note_fail "a lint in one worktree kept another from being trimmed"
seed
LINT_CWD="$main" trim > /dev/null || note_fail "the trim beside a lint in the main checkout failed"
kept "$main" || note_fail "the trim ran under a lint in the main checkout"
gone "$inner" || note_fail "a lint in the main checkout kept a worktree from being trimmed"
seed
# A lint it cannot place: pgrep fails, lsof names no folder, or only that of one
# lint of two, or one it had to escape.
for cwd in broken unknown partial '/caf\xc3\xa9'; do
    LINT_CWD=$cwd trim > /dev/null || note_fail "the trim beside an unreadable lint ($cwd) failed"
    for c in "$main" "$inner" "$outer"; do kept "$c" || note_fail "the trim ran in $c with a lint it could not place ($cwd)"; done
done

# A trim that stops part way in one checkout reports it and still does the
# others; the next run finishes it.
chmod 500 "$cache/0a"
status=0
trim > /dev/null 2>&1 || status=$?
[ "$status" -eq 1 ] || note_fail "an incomplete trim returned $status"
gone "$outer" || note_fail "a failure in one checkout stopped the others"
chmod 700 "$cache/0a"
if [ -e "$cache/0a/old-d" ]; then old "$cache/0a/old-d"; fi
trim > /dev/null || note_fail "the trim after an incomplete one failed"
gone "$main" || note_fail "the trim did not finish after an incomplete one"

# The same with nothing but a directory left: emptied, it no longer looks old.
seed
rm "$cache/0a/old-a" "$cache/0a/data-d"
chmod 500 "$cache/0a"
status=0
trim > /dev/null 2>&1 || status=$?
[ "$status" -eq 1 ] || note_fail "a directory that stayed returned $status"
chmod 700 "$cache/0a"

# A worktree removed while the script runs is no failure and stops nothing.
seed
LINT_VANISH="$cache" trim > /dev/null 2>&1 || note_fail "a cache that went away failed the trim"
gone "$outer" || note_fail "a cache that went away stopped the others"

# A linked cache folder may lead anywhere: never followed.
seed
mv "$outer/.build/go-lint" "$fixture/elsewhere"
ln -s "$fixture/elsewhere" "$outer/.build/go-lint"
trim > /dev/null || note_fail "the trim beside a linked cache failed"
[ -e "$fixture/elsewhere/0a/old-a" ] || note_fail "the trim followed a link"

# --- Swift builds of merged worktrees ---

# Worktrees named by what they are: in main, taken into an umbrella, merged by a
# squash (only GitHub knows), not merged.
tree() { g worktree add -q -b "$2" "$fixture/$1" main; }
work() { git -C "$fixture/$1" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m "$1"; }
tree in-main wt/in-main
tree task wt/task
work task
g worktree add -q -b feature/umbrella "$fixture/umbrella" wt/task
work umbrella
tree squashed wt/squashed
work squashed
tree open feature/open
work open
g branch feature/stacked feature/open
g worktree add -q --detach "$fixture/detached" feature/open
squashed=$(git -C "$fixture/squashed" rev-parse HEAD)
trees="in-main umbrella task squashed open detached"

age() { find "$1" -exec touch -h -t 202001010000 {} +; }
build_in() { # a day-old build of each kind, and a build/ folder
    local d
    for d in WatchtowerDesktop/.build WatchtowerKit/.build WatchtowerMobile/DerivedData build; do
        mkdir -p "$1/$d/out/deep"
        echo x > "$1/$d/out/deep/file"
        age "$1/$d"
    done
}
builds() { # how many builds a checkout still has
    local n=0 d
    for d in WatchtowerDesktop/.build WatchtowerKit/.build WatchtowerMobile/DerivedData; do
        [ ! -e "$1/$d/out/deep/file" ] || n=$((n + 1))
    done
    echo "$n"
}
reseed() {
    local t
    for t in $trees; do build_in "$fixture/$t"; done
    build_in "$main"
}
expect() { # expect <what> <tree=builds>...
    local what=$1 pair
    shift
    for pair in "$@"; do
        [ "$(builds "$fixture/${pair%=*}")" -eq "${pair#*=}" ] ||
            note_fail "$what: ${pair%=*} has $(builds "$fixture/${pair%=*}") builds, not ${pair#*=}"
    done
}

reseed
GH_HEADS=$squashed trim --dry-run > "$fixture/out" || note_fail "the dry run over builds failed"
expect "dry run" in-main=3 umbrella=3 task=3 squashed=3 open=3 main=3
grep -qF "$fixture/task/WatchtowerKit/.build: a build of" "$fixture/out" || note_fail "the dry run does not name a build to remove"

GH_HEADS=$squashed trim > /dev/null || note_fail "removing builds failed"
expect "merged" in-main=0 umbrella=3 task=0 squashed=0 open=3 detached=3 main=3
for t in $trees; do
    [ -e "$fixture/$t/build/out/deep/file" ] || note_fail "the build/ folder of $t was removed"
    [ -z "$(git -C "$fixture/$t" status --porcelain)" ] || note_fail "$t is no longer clean"
done
[ -z "$(find "$main/.git/worktrees" -name trimmed-builds)" ] || note_fail "removed builds stayed in the git folder"

# Without GitHub the squash-merged one waits, the others do not.
reseed
GH_HEADS=broken trim > /dev/null || note_fail "a silent GitHub failed the trim"
expect "no GitHub" in-main=0 task=0 squashed=3 open=3

# A build touched within the day stays, alone: also a new worktree's, which is
# in main because it has no commit yet.
reseed
touch "$fixture/in-main/WatchtowerDesktop/.build/out/deep/file"
trim > /dev/null || note_fail "the trim beside a fresh build failed"
expect "fresh build" in-main=1 task=0

# Uncommitted work, a lock, a process inside or one that names the worktree.
reseed
echo x > "$fixture/in-main/new-file"
trim > /dev/null || note_fail "the trim beside uncommitted work failed"
expect "uncommitted work" in-main=3 task=0
g config status.showUntrackedFiles no
trim > /dev/null || note_fail "the trim beside hidden uncommitted work failed"
expect "hidden uncommitted work" in-main=3
g config --unset status.showUntrackedFiles
rm "$fixture/in-main/new-file"
reseed
g worktree lock "$fixture/in-main"
trim > /dev/null || note_fail "the trim beside a lock failed"
expect "locked" in-main=3 task=0
g worktree unlock "$fixture/in-main"
for cwd in "$fixture/in-main" "$fixture/in-main/WatchtowerKit"; do
    reseed
    PROC_CWD=$cwd trim > /dev/null || note_fail "the trim beside a process failed"
    expect "process in $cwd" in-main=3 task=0
done
for command in "swift build --package-path $fixture/in-main/WatchtowerKit" "tool $fixture/in-main"; do
    reseed
    PROC_COMMAND=$command trim > /dev/null || note_fail "the trim beside a command failed"
    expect "command $command" in-main=3 task=0
done
# A longer name that starts the same is another folder.
reseed
PROC_CWD="$fixture/in-main-2" trim > /dev/null || note_fail "the trim beside a similar name failed"
expect "similar name" in-main=0
# Processes that cannot be listed: nothing goes.
reseed
PROC_CWD=broken trim > /dev/null || note_fail "the trim without a process list failed"
PROC_COMMAND=broken trim > /dev/null || note_fail "the trim without a command list failed"
expect "no process list" in-main=3 task=3

# Somebody comes back while the script measures the first build of a worktree:
# that build and the next ones stay.
reseed
DURING="echo swift build $fixture/in-main/WatchtowerKit > '$fixture/proc'" PROC_FILE="$fixture/proc" \
    trim > /dev/null || note_fail "the trim beside a new process failed"
expect "a new process" in-main=3 task=0
rm "$fixture/proc"
reseed
DURING="git -C '$main' worktree lock '$fixture/in-main'" trim > /dev/null || note_fail "the trim beside a new lock failed"
expect "a new lock" in-main=3 task=0
g worktree unlock "$fixture/in-main"
reseed
DURING="touch '$fixture/in-main/WatchtowerDesktop/.build/out/deep/file'" trim > /dev/null || note_fail "the trim beside a new build failed"
expect "a new build" in-main=1 task=0

reseed
DURING="echo work > '$fixture/in-main/new-file'" trim > /dev/null || note_fail "the trim beside new work failed"
expect "new uncommitted work" in-main=3 task=0
rm "$fixture/in-main/new-file"
reseed
before=$(git -C "$fixture/in-main" rev-parse HEAD)
DURING="git -C '$fixture/in-main' -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m new" \
    trim > /dev/null || note_fail "the trim beside a new commit failed"
expect "a new commit" in-main=3 task=0
git -C "$fixture/in-main" reset -q --hard "$before"

# A folder that lost its .git file sits inside the main checkout, which is
# clean and merged: git answers for that one.
nested="$main/.claude/worktrees/nested"
g worktree add -q -b wt/nested "$nested" feature/open
build_in "$nested"
mv "$nested/.git" "$fixture/nested.git"
trim > /dev/null || note_fail "the trim beside a folder without .git failed"
[ "$(builds "$nested")" -eq 3 ] || note_fail "a folder without .git lost its builds"
mv "$fixture/nested.git" "$nested/.git"

# A build that cannot be moved is reported, whole, and stops no other.
reseed
chmod 500 "$fixture/in-main/WatchtowerKit"
status=0
trim > /dev/null 2>&1 || status=$?
chmod 700 "$fixture/in-main/WatchtowerKit"
[ "$status" -eq 1 ] || note_fail "a build that stayed returned $status"
expect "stuck build" in-main=1 task=0

# What an interrupted run had already moved goes with the next one, whatever
# became of the worktree since.
left="$(git -C "$fixture/open" rev-parse --absolute-git-dir)/trimmed-builds"
mkdir -p "$left/WatchtowerKit-.build/out"
trim > /dev/null || note_fail "the trim after an interrupted one failed"
[ ! -e "$left" ] || note_fail "an interrupted removal was not finished"

# Links are never followed.
reseed
mv "$fixture/in-main/WatchtowerKit/.build" "$fixture/linked-build"
ln -s "$fixture/linked-build" "$fixture/in-main/WatchtowerKit/.build"
trim > /dev/null || note_fail "the trim beside a linked build failed"
[ -e "$fixture/linked-build/out/deep/file" ] || note_fail "the trim followed a linked build"

# A worktree removed while the script runs is no failure, stops nothing, and its
# git folder does not come back.
g worktree remove --force "$fixture/in-main"
g branch -D -q wt/in-main
tree in-main wt/in-main
reseed
gitdir=$(git -C "$fixture/in-main" rev-parse --absolute-git-dir)
BEFORE_MOVE="git -C '$main' worktree remove --force '$fixture/in-main'" trim > "$fixture/out" 2>&1 ||
    note_fail "a worktree that went away failed the trim: $(cat "$fixture/out")"
expect "a removed worktree" task=0
[ ! -e "$fixture/in-main" ] || note_fail "the fixture did not remove the worktree"
[ ! -e "$gitdir" ] || note_fail "the git folder of a removed worktree came back"

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "OK"
