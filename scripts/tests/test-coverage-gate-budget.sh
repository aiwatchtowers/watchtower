#!/bin/bash
# Tests the Go test time budget of scripts/coverage-gate.sh: --budget over a
# timings file, the same check inside --shards, the shard report lines it reads,
# go-test-budget.txt and ci.yml's knob.
#
# The entries name real packages, as the check looks them up in the tree. `go`
# is a stub first in PATH where a shard runs.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
GATE="$SCRIPT_DIR/../coverage-gate.sh"
CI="$SCRIPT_DIR/../../.github/workflows/ci.yml"
unset SHARD COVER_TIMINGS COVER_REPORT COVER_OUT COVER_SHARD_EXTRA COVER_SHARDS GITHUB_ACTIONS GITHUB_STEP_SUMMARY COVER_BUDGET COVER_BUDGET_ENFORCE COVER_BUDGET_LIST COVER_BUDGET_SPREAD

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

TMP="$(mktemp -d "${TMPDIR:-/tmp}/coverage-budget-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
export COVER_BUDGET_LIST="$TMP/list.txt"

# check <label> <warning-mode exit> <enforced exit>: --budget over $TMP/t in both
# modes; out is the enforced run's output, warned the other's.
check() {
    local mode want rc
    for mode in 0 1; do
        if [[ $mode == 0 ]]; then want=$2; else want=$3; fi
        rc=0
        out="$(COVER_BUDGET_ENFORCE=$mode bash "$GATE" --budget "$TMP/t" 2>&1)" || rc=$?
        if [[ $mode == 0 ]]; then warned="$out"; fi
        [[ $rc -eq $want ]] || note_fail "$1: enforce=$mode exits $rc, want $want: $out"
    done
}
says() { [[ "$out" == *"$2"* ]] || note_fail "$1: expected '$2', got: $out"; }
silent() { [[ "$out" != *"$2"* ]] || note_fail "$1: did not expect '$2', got: $out"; }

A=watchtower/internal/ai K=watchtower/internal/kb Q=watchtower/internal/sync CMD=watchtower/cmd DB=watchtower/internal/db

# The general budget: at it is within it, compared at the printed 0.1 s.
printf '# none\n\n' > "$TMP/list.txt"
printf '%s\n' "$A 89.9" "$K 90" "$Q 90.04" > "$TMP/t"
check "at the budget" 0 0
says "at the budget" "0 of 3 packages and slices over"
printf '%s\n' "$A 90.1" "$K 240.5" "$Q 3" > "$TMP/t"
check "over" 0 1
says "over" "$A took 90.1 s, over the 90 s budget"
says "over" "2 of 3 packages and slices over"
[[ "$(grep ' took ' <<<"$out" | awk '{ print $4 }' | tr '\n' ' ')" == "$K $A " ]] || note_fail "over: want the slowest first, got: $out"
[[ "$(COVER_BUDGET=300 COVER_BUDGET_ENFORCE=1 bash "$GATE" --budget "$TMP/t")" == *"0 of 3 "* ]] || note_fail "COVER_BUDGET must set the budget"
# Unset, it only warns.
out="$(bash "$GATE" --budget "$TMP/t")" || note_fail "without COVER_BUDGET_ENFORCE the check must not fail"
says "default mode" "(warning only)"
# A setting it cannot use: nothing is judged, and only the enforced check fails.
for v in COVER_BUDGET=x COVER_BUDGET=0 COVER_BUDGET_SPREAD=x COVER_BUDGET_SPREAD=0.5 COVER_BUDGET_ENFORCE=true; do
    out="$(env GITHUB_ACTIONS=true "$v" bash "$GATE" --budget "$TMP/t" 2>&1)" || note_fail "$v must not fail the warning mode"
    says "$v" "::warning title=Go test time budget::budget check skipped: ${v%%=*} must be"
    [[ "$(grep -c '^coverage-gate: ' <<<"$out")" == 1 && "$(grep -o "got '" <<<"$out" | wc -l)" -eq 2 ]] || note_fail "$v: want only that setting named, got: $out"
    says "$v" "NOTHING was judged"
    silent "$v" " over"
    rc=0
    env COVER_BUDGET_ENFORCE=1 "$v" bash "$GATE" --budget "$TMP/t" > /dev/null 2>&1 || rc=$?
    if [[ "$v" == COVER_BUDGET_ENFORCE=* ]]; then want=0; else want=2; fi
    [[ $rc -eq $want ]] || note_fail "$v, enforced: exits $rc, want $want"
done
if bash "$GATE" --budget "$TMP/absent" > /dev/null 2>&1; then note_fail "a missing timings file must fail"; fi

# A listed package may take its own number, and leaves the list once it fits.
echo "$A 200 slow for a reason (#1)" > "$TMP/list.txt"
echo "$A 200" > "$TMP/t"
check "listed, at its number" 0 0
silent "listed, at its number" "remove it"
echo "$A 200.1" > "$TMP/t"
check "listed, over its number" 0 1
says "listed, over its number" "$A took 200.1 s, over the 200 s allowed by list.txt"
# Removable only if x1.8 (COVER_BUDGET_SPREAD) still fits: 50 s, not 50.1.
for secs in 90 74 50.1 50.04; do
    echo "$A $secs" > "$TMP/t"
    check "listed, within its allowance at $secs" 0 0
    silent "listed, within its allowance at $secs" "$A"
    says "listed, within its allowance at $secs" "0 of 1 packages and slices over, 0 to remove"
done
echo "$A 50" > "$TMP/t"
check "listed, removable" 0 1
says "listed, removable" "$A took 50.0 s, within the general 90 s even on a 1.8 times slower runner: remove it from list.txt"
echo "$A 74" > "$TMP/t"
out="$(COVER_BUDGET_SPREAD=1.2 bash "$GATE" --budget "$TMP/t")" || note_fail "COVER_BUDGET_SPREAD: the warning mode must pass"
says "COVER_BUDGET_SPREAD=1.2" "remove it"

# Slices: each against the package's number; the slowest keeps the line; a
# whole figure of a sliced package judges nothing.
printf '%s\n' "$CMD 200 slices" "$DB 200 slices" > "$TMP/list.txt"
printf '%s\n' "$CMD 1/3 201" "$CMD 2/3 199" "$CMD 3/3 10" "$DB 1/2 50" "$DB 2/2 91" > "$TMP/t"
check "slices" 0 1
says "slices" "$CMD slice 1/3 took 201.0 s, over the 200 s"
says "slices" "1 of 5 packages and slices over, 0 to remove"
printf '%s\n' "$CMD 1100" "$DB 1/2 50" "$DB 2/2 -" > "$TMP/t"
check "a sliced package without all its slices" 0 0
says "a sliced package without all its slices" "NOT judged, no seconds in this run (a cached result?) for 1: $DB slice 2/2"
says "a sliced package without all its slices" "NOT judged, budgeted per slice and given as a whole package: $CMD"
says "a sliced package without all its slices" "2 not judged"
silent "a sliced package without all its slices" "remove it"
printf '%s\n' "$CMD 1/3 50" "$DB 2/2 201" > "$TMP/t"
check "slices the file lacks" 0 1
says "slices the file lacks" "for 3: $CMD slice 2/3, $CMD slice 3/3, $DB slice 1/2"
says "slices the file lacks" "$DB slice 2/2 took 201.0 s, over the 200 s"
silent "slices the file lacks" "remove it"
printf '%s\n' "$CMD 1/2 50" "$CMD 2/2 40" "$DB 1/1 200" > "$TMP/t"
check "every slice removable" 0 1
says "every slice removable" "$CMD took 50.0 s, within"

# No seconds is said, never "under budget"; an unreadable line too, and that
# fails the enforced check.
echo "$A 200 reason" > "$TMP/list.txt"
printf '%s\n' "$K -" "$Q 5" > "$TMP/t"
check "no seconds" 0 0
says "no seconds" "for 2: $A, $K"
says "no seconds" "0 of 1 packages and slices over"
says "no seconds" "2 not judged"
: > "$TMP/t"
check "no timings" 0 0
says "no timings" "NOTHING was judged: 1 without seconds, 0 lines unreadable"
silent "no timings" " over"
# Nothing judged: one warning, in both modes, and still no failure here.
printf 'ok  \t%s\t(cached)\n%s 1100\n' "$K" "$CMD" > "$TMP/t"
GITHUB_ACTIONS=true check "all cached" 0 0
for out in "$out" "$warned"; do
    says "all cached" "::warning title=Go test time budget::nothing was judged: 2 without seconds, 1 whole instead of per slice, 0 lines unreadable"
    [[ "$(grep -c '^::' <<<"$out")" == 1 ]] || note_fail "all cached: want one annotation, got: $out"
done
printf '%s\n' "$K soon" "$K 0/3 5" "$K 4/3 5" > "$TMP/t"
check "every line unreadable" 0 1
says "every line unreadable" "NOTHING was judged: 1 without seconds, 3 lines unreadable"
silent "every line unreadable" " over"
printf '%s\n' "$K 5" "$Q fast" $'\x01\xff <html>' "$K 1 2 3" "$Q coverage: 0.0% of statements" "$Q coverage:" > "$TMP/t"
check "garbled timings" 0 1
says "garbled timings" "the timings have line 2 that is not"
says "garbled timings" "4 lines unreadable"
printf '%s\n' "$K 75 raw=unavailable" "$K 75 raw=" "$Q 5 raw=10" > "$TMP/t"
check "a garbled raw figure" 0 1
says "a garbled raw figure" "0 of 1 packages and slices over, 0 to remove from list.txt, 1 not judged, 2 lines unreadable"

# go test's own lines, a trailing s, CRLF.
: > "$TMP/list.txt"
printf 'ok  \t%s\t101.5s\tcoverage: 80.0%% of statements\nok  \t%s\t(cached)\n%s 95.5s\n' "$A" "$K" "$Q" > "$TMP/t"
check "go test's lines" 0 1
says "go test's lines" "$A took 101.5 s, over the 90 s budget"
says "go test's lines" "$Q took 95.5 s, over the 90 s budget"
says "go test's lines" "for 1: $K"
says "go test's lines" "2 of 2 packages and slices over, 0 to remove from list.txt, 1 not judged, 0 lines unreadable"
printf 'ok  \t%s\t[no seconds]\n' "$A" > "$TMP/t"
check "an ok line without seconds" 0 1
says "an ok line without seconds" "NOTHING was judged"
printf 'ok  \t%s\t500\n' "$A" > "$TMP/t"
check "an ok line whose figure has no s" 0 1
says "an ok line whose figure has no s" "1 lines unreadable"
printf '%s 95\r\n\r\nok  \t%s\t5s\r\n' "$A" "$K" > "$TMP/t"
check "CRLF timings" 0 1
says "CRLF timings" "1 of 2 packages and slices over, 0 to remove from list.txt, 0 not judged, 0 lines unreadable"

# The whole output of go test ./...: a failed package counts by its seconds, what
# is about no package's time is passed over.
: > "$TMP/list.txt"
{
    printf '?   \t%s\t[no test files]\n' watchtower/internal/x
    printf '\t%s\t\tcoverage: 0.0%% of statements\n' watchtower/internal/y
    printf '%s\n' "=== RUN   TestX" "--- FAIL: TestX (0.00s)" "    x_test.go:12: got 1, want 2" FAIL "coverage: 80.0% of statements" "exit status 1"
    printf 'FAIL\t%s\t120.5s\n' "$A"
    printf 'FAIL\t%s [build failed]\n' "$K"
    printf '%s\n' "panic: boom" "goroutine 1 [running]:" "$A.TestX(0x14000102b60)" "created by testing.(*T).Run in goroutine 1"
    printf '\t/src/internal/ai/x_test.go:12 +0x1c\n'
    printf '%s\n' "2026/01/01 10:00:00 a log line" "testing: warning: no tests to run" "x_test.go:3:1: undefined: x" "free text 5" "ok then" "FAIL soon" "# $A"
    printf 'PASS\nok  \t%s\t5s\n' "$Q"
} > "$TMP/t"
check "go test ./..." 0 1
says "go test ./..." "$A took 120.5 s, over the 90 s budget"
says "go test ./..." "for 1: $K"
says "go test ./..." "1 of 2 packages and slices over, 0 to remove from list.txt, 1 not judged, 0 lines unreadable"
printf '    %s soon\n' "$K" > "$TMP/t"
check "an indented package line" 0 1
says "an indented package line" "1 lines unreadable"
printf 'FAIL\t%s\tsoon\nok  \twatchtower/a[b]\t5s\n' "$K" > "$TMP/t"
check "package lines of go test that do not parse" 0 1
says "package lines of go test that do not parse" "2 lines unreadable"

# A step of the check that fails is no verdict.
mkdir -p "$TMP/nosort"
printf '#!/bin/bash\nexit 1\n' > "$TMP/nosort/sort"
chmod +x "$TMP/nosort/sort"
PATH="$TMP/nosort:$PATH" check "the check itself fails" 0 2
says "the check itself fails" "NOTHING was judged"
# badawk <text>: an awk that fails on the program with that text.
mkdir -p "$TMP/badawk"
badawk() {
    printf '#!/bin/bash\ncase "$*" in *"%s"*) exit 1 ;; esac\nexec "%s" "$@"\n' "$1" "$(command -v awk)" > "$TMP/badawk/awk"
    chmod +x "$TMP/badawk/awk"
}
echo "$K 5" > "$TMP/t"
badawk "Nothing over."
PATH="$TMP/badawk:$PATH" check "the summary's awk fails" 0 0
says "the summary's awk fails" "could not make the step summary"
badawk "lines unreadable"
PATH="$TMP/badawk:$PATH" check "the printing awk fails" 0 2
says "the printing awk fails" "check skipped, NOTHING was judged"

# A list line that cannot be used is named by its number; nothing is judged,
# and only the enforced check fails.
echo "$K 500" > "$TMP/t"
# skipped <label> <message>: the check is refused, in both modes for <message>.
skipped() {
    local GITHUB_ACTIONS=true
    export GITHUB_ACTIONS
    check "$1" 0 2
    says "$1" "::error title=Go test time budget::budget check skipped: $2"
    silent "$1" "$K took"
    out="$warned"
    says "$1, warned" "coverage-gate: $2"
    says "$1, warned" "check skipped, NOTHING was judged"
    [[ "$(grep -c '^::warning title=Go test time budget::budget check skipped: ' <<<"$out")" == 1 ]] || note_fail "$1: want one annotation, got: $out"
    silent "$1, warned" "$K took"
    silent "$1, warned" "of 0 packages"
}
# bad_line <label> <line> <message>
bad_line() {
    printf '# c\n%s 200 ok\n%s\n' "$A" "$2" > "$TMP/list.txt"
    skipped "$1" "list.txt line 3: $3"
}
bad_line "no number" "$K soon enough" "want '<package>"
bad_line "no reason" "$K 200" "want '<package>"
bad_line "zero" "$K 0 reason" "want '<package>"
bad_line "a bare name" "kb 200 reason" "want '<package>"
bad_line "twice" "$A 300 reason" "$A is listed twice"
bad_line "a removed package" "watchtower/internal/gone 200 reason" "watchtower/internal/gone is no package with tests in the tree"
bad_line "at the budget" "$K 90 reason" "$K is allowed 90 s, which is not above the general 90 s"
echo "$K 200 reason" > "$TMP/list.txt"
COVER_BUDGET=300 skipped "below a raised budget" "list.txt line 1: $K is allowed 200 s, which is not above the general 300 s"
rm "$TMP/list.txt"
skipped "no list" "cannot read the budget list"
mkdir "$TMP/list.txt"
skipped "a directory as the list" "cannot read the budget list"
rmdir "$TMP/list.txt"
: > "$TMP/list.txt"
chmod 000 "$TMP/list.txt"
if [[ ! -r "$TMP/list.txt" ]]; then skipped "an unreadable list" "cannot read the budget list"; fi # root reads it
rm -f "$TMP/list.txt"
echo "$K x" > "$TMP/list.txt"
GITHUB_STEP_SUMMARY="$TMP/skipsum" bash "$GATE" --budget "$TMP/t" > /dev/null || note_fail "a skipped check with a summary must pass"
grep -q '^Check skipped, nothing was judged: list.txt line 1' "$TMP/skipsum" || note_fail "the summary must say the check was skipped"
printf '%s 200 the last line has no newline, the file CRLF\r\n\r\n%s 200 reason' "$A" "$K" > "$TMP/list.txt"
echo "$K 150" > "$TMP/t"
check "CRLF, no newline at the end" 0 0

# Annotations: on GitHub only, ten at most, the slowest; the summary has all.
: > "$TMP/list.txt"
for i in $(seq 1 12); do echo "watchtower/internal/p$i $((100 + i))"; done > "$TMP/t"
check "off GitHub" 0 1
silent "off GitHub" "::"
out="$(GITHUB_ACTIONS=true GITHUB_STEP_SUMMARY="$TMP/summary" bash "$GATE" --budget "$TMP/t")" || note_fail "annotations: the warning mode must pass"
[[ "$(grep -c '^::warning title=Go test time budget::' <<<"$out")" == 10 ]] || note_fail "annotations: want 10, got: $out"
grep -q '^::warning .*internal/p12 took' <<<"$out" || note_fail "annotations: the slowest must have one"
[[ "$(grep -c '^go test budget: .* took ' <<<"$out")" == 12 ]] || note_fail "annotations: the log must name all 12"
[[ "$(grep -c '^| watchtower/internal/p[0-9]* | [0-9.]* | 90 | over |$' "$TMP/summary")" == 12 ]] || note_fail "summary: want 12 rows, got: $(cat "$TMP/summary")"
[[ "$(grep -A2 '^| Package' "$TMP/summary" | tail -1)" == "| watchtower/internal/p12 |"* ]] || note_fail "summary: want the slowest first"
out="$(COVER_BUDGET_ENFORCE=1 GITHUB_ACTIONS=true bash "$GATE" --budget "$TMP/t")" && note_fail "annotations: the enforced mode must fail"
says "enforced annotations" "::error title="
out="$(GITHUB_STEP_SUMMARY="$TMP" bash "$GATE" --budget "$TMP/t" 2>&1)" || note_fail "an unwritable summary must not fail the check"
says "unwritable summary" "could not write the step summary"
# summary <list> <timings>: the summary of a run over them.
summary() {
    printf '%s\n' "$1" > "$TMP/list.txt"
    printf '%s\n' "$2" > "$TMP/t"
    : > "$TMP/sum"
    GITHUB_STEP_SUMMARY="$TMP/sum" bash "$GATE" --budget "$TMP/t" > /dev/null || note_fail "summary: the run failed"
    cat "$TMP/sum"
}
[[ "$(summary "" "$A 5")" == *"Nothing over."* ]] || note_fail "summary: want 'Nothing over.', got: $(cat "$TMP/sum")"
[[ "$(summary "" "$A -")" == *"Nothing was judged."* ]] || note_fail "summary: want 'Nothing was judged.', got: $(cat "$TMP/sum")"
[[ "$(summary "$A 200 reason" "$A 5")" == *"| $A | 5.0 | 200 | remove from list.txt |"* ]] || note_fail "summary: want the remove row, got: $(cat "$TMP/sum")"

# --shards. Shard 1 has cmd: 700 s in 100 s of wall-clock, 7 at once, so its
# seconds count half (LANES 3.5).
BUD="$TMP/reports"
mkdir -p "$BUD"
for k in 1 2; do printf 'tree %s\n' "$CMD" "$DB" "$A" "$K" "$Q" watchtower/internal/x > "$BUD/shard.${k}of2.txt"; done
printf '%s\n' "ran $CMD" "ran $A" "wall 100" "slice $CMD 1/2 250" "slice $CMD 2/2 150" "time $CMD 400" "time $A 170" \
    "slice $DB 1/2 130" "time $DB 130" >> "$BUD/shard.1of2.txt"
printf '%s\n' "ran $K" "ran $Q" "ran watchtower/internal/x" "wall 100" "time $K 170" "none watchtower/internal/x" "slice $DB 2/2 95" "time $DB 95" >> "$BUD/shard.2of2.txt"
echo "$CMD 120 slices" > "$TMP/list.txt"
# shards <enforce>: runs it; the timings into $TMP/next, the rest into out.
shards() { COVER_TIMINGS="$K 10" COVER_BUDGET_ENFORCE=$1 bash "$GATE" --shards "$BUD" 2>&1 > "$TMP/next"; }
out="$(shards 0)" || note_fail "--shards: the warning mode must pass: $out"
says "--shards" "$CMD slice 1/2 took 125.0 s (250.0 s in a crowded shard, scaled), over the 120 s"
says "--shards, not averaged with the old 10 s" "$K took 170.0 s, over the 90 s budget"
says "--shards" "$DB slice 2/2 took 95.0 s, over"
says "--shards" "3 of 6 packages and slices over"
says "--shards, a package that ran without seconds" "for 1: $Q"
[[ "$(tr '\n' ' ' < "$TMP/next")" == "$CMD 200 $A 85 $K 90 $DB#1of2 65 $DB#2of2 95 " ]] || note_fail "--shards: stdout must be the timings alone, got: $(cat "$TMP/next")"
out="$(shards 1)" && note_fail "--shards: the enforced mode must fail"
[[ "$(wc -l < "$TMP/next")" -eq 5 ]] || note_fail "--shards: the timings must be written before the budget fails"
# Two branches each listed the same package and merged cleanly: main's timings
# are still written and the job stays green.
printf '%s\n' "$CMD 120 one" "$CMD 130 two" > "$TMP/list.txt"
out="$(shards 0)" || note_fail "--shards: an unusable list must not fail the warning mode"
says "--shards, bad list" "list.txt line 2: $CMD is listed twice"
[[ "$(wc -l < "$TMP/next")" -eq 5 ]] || note_fail "--shards, bad list: the timings must be written"
rc=0
out="$(shards 1)" || rc=$?
[[ $rc -eq 2 ]] || note_fail "--shards, bad list, enforced: exits $rc, want 2"
# No helper command of the check may cost the timings, on either path.
mkdir -p "$TMP/broken"
for list in "$CMD 120 one" "$CMD soon"; do
    echo "$list" > "$TMP/list.txt"
    for tool in basename cat mktemp sed; do
        printf '#!/bin/bash\nexit 1\n' > "$TMP/broken/$tool"
        chmod +x "$TMP/broken/$tool"
        out="$(PATH="$TMP/broken:$PATH" GITHUB_STEP_SUMMARY="$TMP/sum" shards 0)" || note_fail "--shards, $tool fails, list '$list': must pass, got: $out"
        says "--shards, $tool fails" "go test budget: "
        [[ "$(wc -l < "$TMP/next")" -eq 5 ]] || note_fail "--shards, $tool fails: the timings must be written"
        rm "$TMP/broken/$tool"
    done
done
# Removable: every slice of cmd fits even x1.8 (125 and 75 s, budget 230).
echo "$CMD 240 slices" > "$TMP/list.txt"
out="$(COVER_BUDGET=230 shards 0)" || note_fail "--shards: a removable entry must not fail the warning mode"
says "--shards, removable" "$CMD took 125.0 s (250.0 s in a crowded shard, scaled), within the general 230 s even"
out="$(COVER_BUDGET=230 shards 1)" && note_fail "--shards: a removable entry must fail the enforced mode"
# A report without any seconds: a warning, and no pass once enforced.
mkdir -p "$TMP/noseconds"
for k in 1 2; do grep -vE '^(time|slice|part) ' "$BUD/shard.${k}of2.txt" > "$TMP/noseconds/shard.${k}of2.txt"; done
: > "$TMP/list.txt"
out="$(BUD="$TMP/noseconds" GITHUB_ACTIONS=true shards 0)" || note_fail "--shards, no seconds: the warning mode must pass"
says "--shards, no seconds" "::warning title=Go test time budget::nothing was judged: 5 without seconds"
rc=0
out="$(BUD="$TMP/noseconds" GITHUB_ACTIONS=true shards 1)" || rc=$?
[[ $rc -eq 2 ]] || note_fail "--shards, no seconds, enforced: exits $rc, want 2"
says "--shards, no seconds, enforced" "::warning title=Go test time budget::nothing was judged: 5 without seconds"
# A locale with a decimal comma (the first the machine has) reads the same.
COMMA=""
locales="$(locale -a 2> /dev/null || true)"
for l in de_DE fr_FR es_ES it_IT ru_RU uk_UA; do
    for l in "$l.UTF-8" "$l.utf8"; do
        if [[ -z "$COMMA" ]] && grep -qxF "$l" <<<"$locales"; then COMMA="$l"; fi
    done
done
cp -R "$BUD" "$TMP/comma"
sed 's/^\(slice .* 2\/2\) 95$/\1 100.5/' "$BUD/shard.2of2.txt" > "$TMP/comma/shard.2of2.txt"
if [[ -z "$COMMA" ]]; then
    echo "comma locale: not installed, skipped"
else
    out="$(BUD="$TMP/comma" LC_ALL="$COMMA" shards 0)" || note_fail "--shards, comma locale: must pass"
    says "--shards, comma locale" "$DB slice 2/2 took 100.5 s, over"
fi
: > "$TMP/list.txt"
# A cancelled shard has no report: that fails before the budget says anything.
mkdir -p "$TMP/cancelled"
cp "$BUD/shard.1of2.txt" "$TMP/cancelled/"
BUD="$TMP/cancelled"
out="$(shards 0)" && note_fail "a missing shard must fail --shards"
says "a missing shard" "shard report 2of2 missing"
silent "a missing shard" "go test budget"

# A real shard run (stubbed go) writes the lines --shards reads.
mkdir -p "$TMP/bin"
printf '%s\n' "$CMD" "$DB" "$A" "$K" "$Q" watchtower/internal/x > "$TMP/pkgs"
cat > "$TMP/bin/go" <<STUB
#!/bin/bash
if [[ "\$1" == list ]]; then cat "$TMP/pkgs"; exit 0; fi
shift
if [[ " \$* " == *" -list "* ]]; then printf 'TestOne\nTestTwo\nTestThree\n'; exit 0; fi
prev=""
for a in "\$@"; do
    if [[ "\$prev" == -coverprofile ]]; then
        printf 'mode: set\n%s/a.go:1.1,2.2 1 1\n' "\$1" > "\$a"
        took=100.5s
        if [[ "\$1 \$a" == "$CMD "*/1.cov ]]; then took="(cached)"; fi
        printf 'ok  \t%s\t%s\tcoverage: 1.0%% of statements\n' "\$1" "\$took"
        exit 0
    fi
    prev="\$a"
done
printf 'ok  \t%s\t1.5s\tcoverage: 9.0%% of statements\n' "$A"
printf 'ok  \t%s\t(cached)\tcoverage: 9.0%% of statements\n' "$K"
printf '\t%s\t\tcoverage: 0.0%% of statements\n' "$Q"
printf '?   \t%s\t[no test files]\n' watchtower/internal/x
STUB
chmod +x "$TMP/bin/go"
: > "$TMP/thresholds"
# shard_run <dir>: the run, its report into <dir>.
shard_run() {
    PATH="$TMP/bin:$PATH" CMD_SHARDS=2 DB_SHARDS=1 COVER_REPORT=1 SHARD=1/1 COVER_OUT="$1" bash "$GATE" "$TMP/thresholds" > "$TMP/run" 2>&1 \
        || note_fail "the shard run failed: $(cat "$TMP/run")"
}
if [[ -n "$COMMA" ]]; then
    LC_ALL="$COMMA" shard_run "$TMP/commaout"
    grep -qx "time $DB 100.5" "$TMP/commaout/shard.1of1.txt" || note_fail "a shard's report, comma locale: $(cat "$TMP/commaout/shard.1of1.txt")"
fi
shard_run "$TMP/out"
[[ "$(grep -E '^(slice|none)' "$TMP/out/shard.1of1.txt" | sort | tr '\n' ',')" == "none $Q,none watchtower/internal/x,slice $CMD 1/2 100.5,slice $CMD 2/2 -,slice $DB 1/1 100.5," ]] \
    || note_fail "the report's slice and none lines: $(cat "$TMP/out/shard.1of1.txt")"
sed 's/^wall .*/wall 1000/' "$TMP/out/shard.1of1.txt" > "$TMP/r" && cp "$TMP/r" "$TMP/out/shard.1of1.txt"
BUD="$TMP/out"
out="$(shards 0)" || note_fail "the run's own report must be read: $out"
says "end to end" "for 2: $CMD slice 2/2, $K"
says "end to end" "2 of 3 packages and slices over"

# The tracked list is usable, and ci.yml's knob.
unset COVER_BUDGET_LIST
echo "$K 5" > "$TMP/t"
check "go-test-budget.txt" 0 0
says "go-test-budget.txt" "0 of 1 packages and slices over"
job="$(awk '$0 == "  go-coverage:" { on = 1; next } on && /^  [a-z][a-z0-9-]*:$/ { exit } on' "$CI")"
grep -qx '          COVER_BUDGET_ENFORCE: "[01]"' <<<"$job" || note_fail "ci.yml's go-coverage job lacks COVER_BUDGET_ENFORCE"

if [[ $FAILURES -ne 0 ]]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "PASS: coverage-gate budget"
