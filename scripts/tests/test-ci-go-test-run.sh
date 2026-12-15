#!/bin/bash
# Tests scripts/ci-go-test-run.sh, the wrapper CI uses for `go test -run`
# steps whose regex must select something: a stub `go` on PATH prints canned
# `go test -v` output, and the wrapper must fail when a package or an
# alternative of the regex ran no test. Then checks the Linux job's
# database steps in .github/workflows/ci.yml go through the wrapper with
# the Stage 3 names, and that every alternative of every wrapped regex
# names a test that exists in the packages it is given.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
RUN="$ROOT/scripts/ci-go-test-run.sh"
CI="$ROOT/.github/workflows/ci.yml"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT
mkdir -p "$WORK_DIR/bin"

# The stub prints $WORK_DIR/out and exits with $WORK_DIR/rc; it records its
# arguments so a case can check what the wrapper passed on.
cat > "$WORK_DIR/bin/go" <<EOF
#!/bin/bash
printf '%s\n' "\$*" > "$WORK_DIR/args"
cat "$WORK_DIR/out"
exit "\$(cat "$WORK_DIR/rc")"
EOF
chmod +x "$WORK_DIR/bin/go"

# expect <want-exit> <label> <regex> <go-exit> <<< "<go output>"
expect() {
    local want="$1" label="$2" re="$3"
    cat > "$WORK_DIR/out"
    printf '%s\n' "$4" > "$WORK_DIR/rc"
    local got=0
    PATH="$WORK_DIR/bin:$PATH" bash "$RUN" "$re" ./internal/a ./internal/b > "$WORK_DIR/log" 2>&1 || got=$?
    if [ "$got" = "$want" ]; then
        echo "ok: $label → exit $got"
    else
        note_fail "$label: exit $got, want $want"
        sed 's/^/    /' "$WORK_DIR/log"
    fi
}

expect 0 "every alternative ran" 'TestA|TestB_' 0 <<'EOF'
=== RUN   TestA
--- PASS: TestA (0.00s)
=== RUN   TestB_One
--- PASS: TestB_One (0.00s)
ok  	watchtower/internal/a	0.1s
ok  	watchtower/internal/b	0.1s
EOF
grep -qx -- 'test -v -run TestA|TestB_ ./internal/a ./internal/b' "$WORK_DIR/args" \
    && echo "ok: the wrapper runs go test -v -run <regex> <packages>" \
    || note_fail "the wrapper passed '$(cat "$WORK_DIR/args")' to go test"

expect 1 "an alternative that ran nothing" 'TestA|TestGone' 0 <<'EOF'
=== RUN   TestA
--- PASS: TestA (0.00s)
ok  	watchtower/internal/a	0.1s
ok  	watchtower/internal/b	0.1s
EOF

expect 1 "a package with no tests to run" 'TestA' 0 <<'EOF'
=== RUN   TestA
--- PASS: TestA (0.00s)
ok  	watchtower/internal/a	0.1s
testing: warning: no tests to run
PASS
ok  	watchtower/internal/b	0.1s [no tests to run]
EOF

expect 2 "a failing go test keeps its exit" 'TestA' 2 <<'EOF'
=== RUN   TestA
--- FAIL: TestA (0.00s)
FAIL	watchtower/internal/a	0.1s
EOF

expect 0 "a subtest that ran" 'TestRun_KeyOrigin/unsupported' 0 <<'EOF'
=== RUN   TestRun_KeyOrigin
=== RUN   TestRun_KeyOrigin/unsupported
--- PASS: TestRun_KeyOrigin (0.00s)
    --- PASS: TestRun_KeyOrigin/unsupported (0.00s)
ok  	watchtower/internal/a	0.1s
ok  	watchtower/internal/b	0.1s
EOF

# The parent still runs when the subtest is gone; plain go test passes.
expect 1 "a subtest that is gone" 'TestRun_KeyOrigin/unsupported' 0 <<'EOF'
=== RUN   TestRun_KeyOrigin
--- PASS: TestRun_KeyOrigin (0.00s)
ok  	watchtower/internal/a	0.1s
ok  	watchtower/internal/b	0.1s
EOF

# A skipped test counts as not run: on Linux a skip would hide the path.
expect 1 "an alternative whose only test skipped" 'TestA|TestS' 0 <<'EOF'
=== RUN   TestA
--- PASS: TestA (0.00s)
=== RUN   TestS
    s_test.go:9: not on this OS
--- SKIP: TestS (0.00s)
ok  	watchtower/internal/a	0.1s
ok  	watchtower/internal/b	0.1s
EOF

expect 2 "a regex with groups is refused" '(TestA|TestB)' 0 <<'EOF'
EOF

# awk ERE reads escapes differently from Go's RE2, so the wrapper refuses them.
expect 2 "a regex with a backslash is refused" 'TestA\d|TestB' 0 <<'EOF'
EOF

expect 1 "a package with no test files" 'TestA' 0 <<'EOF'
=== RUN   TestA
--- PASS: TestA (0.00s)
ok  	watchtower/internal/a	0.1s
?   	watchtower/internal/b	[no test files]
EOF

# The Linux job's steps. The brief's names, verbatim, plus the restore tests.
job="$(awk '/^  go-linux-arm64:$/ { on = 1; print; next } on && /^  [a-z][a-z0-9-]*:$/ { exit } on' "$CI")"
[ -n "$job" ] || note_fail "no go-linux-arm64 job in ci.yml"
wrapped="$(printf '%s\n' "$job" | grep -oE "scripts/ci-go-test-run\.sh '[^']+'( \./[^ ]+)+" || true)"
want_lines=(
    "scripts/ci-go-test-run.sh '^TestSwapFiles_Exchanges\$' ./internal/fsutil"
    "scripts/ci-go-test-run.sh 'TestRun_KeyOrigin/unsupported' ./internal/dbencrypt"
)
for w in "${want_lines[@]}"; do
    printf '%s\n' "$wrapped" | grep -qxF -- "$w" && echo "ok: Linux job runs: $w" || note_fail "Linux job lost: $w"
done
stage3="$(printf '%s\n' "$wrapped" | grep -F ' ./internal/fsutil ./internal/dbencrypt' || true)"
if [ -z "$stage3" ]; then
    note_fail "Linux job has no wrapped go test over ./internal/fsutil ./internal/dbencrypt"
else
    re="$(printf '%s\n' "$stage3" | sed -E "s/^[^']*'([^']*)'.*/\1/")"
    for name in TestSwapFiles TestInspect TestDue TestReadRestore TestRun_ TestCheckDir TestFindCopies TestDeleteCopies TestRestore TestClassifyRestoreKey TestLockSHMDeadMan TestCheck_; do
        case "|$re|" in *"|$name|"*) echo "ok: Stage 3 regex has $name" ;; *) note_fail "Stage 3 regex lost $name" ;; esac
    done
fi
printf '%s\n' "$job" | grep -qE '^ +(run: +)?go test .*-run' \
    && note_fail "a go test -run step in the Linux job bypasses scripts/ci-go-test-run.sh" \
    || echo "ok: every go test -run in the Linux job goes through the wrapper"

# Every alternative of every wrapped regex names a real test in its packages
# (the runner checks what ran; this catches a rename before CI does).
while IFS= read -r line; do
    [ -n "$line" ] || continue
    re="$(printf '%s\n' "$line" | sed -E "s/^[^']*'([^']*)'.*/\1/")"
    pkgs="$(printf '%s\n' "$line" | sed -E "s/^[^']*'[^']*' //")"
    : > "$WORK_DIR/names"
    : > "$WORK_DIR/subs"
    for p in $pkgs; do
        dir="${p#./}"; deep=0
        case "$dir" in */...) dir="${dir%/...}"; deep=1 ;; esac
        if [ "$deep" = 1 ]; then files="$(find "$ROOT/$dir" -name '*_test.go')"; else files="$(find "$ROOT/$dir" -maxdepth 1 -name '*_test.go')"; fi
        for f in $files; do
            sed -nE 's/^func (Test[A-Za-z0-9_]*)\(.*/\1/p' "$f" >> "$WORK_DIR/names"
            grep -ohE 't\.Run\("[^"]+"' "$f" | sed -E 's/^t\.Run\("//; s/"$//; s/ /_/g' >> "$WORK_DIR/subs" || true
        done
    done
    top="${re%%/*}"; sub=""
    [ "$top" != "$re" ] && sub="${re#*/}"
    IFS='|' read -ra alts <<< "$top"
    for alt in "${alts[@]}"; do
        grep -qE -- "$alt" "$WORK_DIR/names" && echo "ok: '$alt' names a test in $pkgs" || note_fail "'$alt' matches no test in $pkgs"
    done
    if [ -n "$sub" ]; then
        IFS='|' read -ra alts <<< "$sub"
        for alt in "${alts[@]}"; do
            grep -qE -- "$alt" "$WORK_DIR/subs" && echo "ok: subtest '$alt' exists in $pkgs" || note_fail "subtest '$alt' matches no t.Run in $pkgs"
        done
    fi
done <<< "$wrapped"

if [ "$FAILURES" -gt 0 ]; then
    echo "test-ci-go-test-run: $FAILURES failure(s)"
    exit 1
fi
echo "test-ci-go-test-run: all ok"
