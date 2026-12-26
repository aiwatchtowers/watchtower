#!/bin/bash
# scripts/trim-lint-caches.sh removes the lint cache entries unused for over a
# day in every checkout of the repository, except where a lint is running.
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
g commit -q --allow-empty -m init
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
[ "$LINT_CWD" != unknown ] || exit 1
printf 'p4242\nfcwd\nn%s\n' "$LINT_CWD"
STUB
chmod +x "$fixture/bin/pgrep" "$fixture/bin/lsof"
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
LINT_VANISH="$cache" trim > /dev/null || note_fail "a cache that went away failed the trim"
gone "$outer" || note_fail "a cache that went away stopped the others"

# A linked cache folder may lead anywhere: never followed.
seed
mv "$outer/.build/go-lint" "$fixture/elsewhere"
ln -s "$fixture/elsewhere" "$outer/.build/go-lint"
trim > /dev/null || note_fail "the trim beside a linked cache failed"
[ -e "$fixture/elsewhere/0a/old-a" ] || note_fail "the trim followed a link"

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "OK"
