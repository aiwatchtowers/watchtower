#!/bin/bash
# Checks the gate's `swift`, `mobile`, `go_input`, `deck` and `guide` path
# filters in .github/workflows/ci.yml against what the tests actually read
# outside their own trees, so a new cross-read cannot silently escape the
# filter and leave a pull request or a push to a feature branch untested:
#   1. a Swift test's string literal that names a tracked repo file outside
#      the three Swift trees (an exact file, an interpolated prefix such as
#      "internal/x/testdata/\(name)", a testdata directory, or — in a test
#      that walks up to the repo root with #filePath or a repoRoot helper — a
#      directory, whose files it lists, or a top-level name appended by
#      itself) must match a `swift` glob, and any tracked repo file a phone
#      test names that way must match the `mobile` glob;
#   2. a Go test's Swift-tree or docs/ path (a literal, or filepath.Join's
#      literal components), or a Swift-tree path a shell test names (`make
#      test-scripts` runs in Go Test), must match a `go_input` glob — except
#      docs/guide, whose importers Guide Check must test. Two inputs no
#      literal scan of the Go tests can see are checked by themselves: the
#      */Sources trees a Go test globs, and a top-level *.md a shell test
#      names;
#   3. the Swift test files that run a Go toolchain are the two the filter
#      maps (CodeNavRealCLITests, and GoInteropHelper, which builds the
#      interop helper for SQLCipherInteropTests and DatabaseManagerKeyedTests),
#      and the Go packages they build stay inside the `swift` globs (when a
#      Go toolchain that can load the module is on PATH).
#   4. a Stream Deck test's '../…' literal that leaves streamdeck/ must match
#      the `deck` glob, and a guide page's link that leaves docs/guide (its
#      tests check the file exists) the `guide` glob. The deck scan reads one
#      literal that starts with ../ and names the file; a bare parent chain
#      or a literal that starts with a top-level source directory fails here.
#      Guide Check runs this script too: a guide-only change skips the jobs
#      above.
# Not seen: a path put together at run time (a variable, a list a test reads
# from a file). Other directory literals in Swift tests are labels or fake
# folders; a bare top-level Swift directory on the Go side is a skip list, not
# a read. On the Swift side also: a literal with a space in it, and the calls of
# a helper that prepends a folder (only the folder in the helper is checked, not
# the name each call passes). In a Stream Deck test also: a literal that starts
# with ./ or /.., a path joined from single segments, and a top-level file or
# a top-level directory the rule does not list.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CI="$ROOT/.github/workflows/ci.yml"
cd "$ROOT"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT

# The globs of one filter of the gate's `scope` step, as anchored EREs (the
# dorny/paths-filter picomatch subset we use: **, *, ?, {a,b}). Lines with a
# change-status prefix (`deleted|renamed: …`) are not path coverage.
filter_regexes() { # filter_regexes <workflow-file> <name>
    awk -v want="$2" '
        /^            [a-z_]+:$/ { key = $1; sub(/:$/, "", key); next }
        /^              - '\''/ && key == want { g = $0; sub(/^ *- '\''/, "", g); sub(/'\''$/, "", g); print g; next }
        /^              (- |#)/ { next }
        { key = "" }
    ' "$1" | awk '
        {
            g = $0; re = ""; brace = 0
            for (i = 1; i <= length(g); i++) {
                c = substr(g, i, 1)
                if (substr(g, i, 3) == "**/") { re = re "(.*/)?"; i += 2 }
                else if (substr(g, i, 2) == "**") { re = re ".*"; i += 1 }
                else if (c == "*") re = re "[^/]*"
                else if (c == "?") re = re "[^/]"
                else if (c == "{") { re = re "("; brace++ }
                else if (c == "}" && brace > 0) { re = re ")"; brace-- }
                else if (c == "," && brace > 0) re = re "|"
                else if (index(".+()|^$[]\\", c) > 0) re = re "\\" c
                else re = re c
            }
            print "^" re "$"
        }'
}

# Prints the paths from stdin that no regex in file $1 matches.
uncovered() { # uncovered <regex-file>
    awk 'NR == FNR { re[++n] = $0; next }
         { ok = 0; for (i = 1; i <= n; i++) if ($0 ~ re[i]) { ok = 1; break } if (!ok) print }' "$1" -
}

filter_regexes "$CI" swift > "$WORK_DIR/swift.re"
filter_regexes "$CI" go_input > "$WORK_DIR/go_input.re"
filter_regexes "$CI" mobile > "$WORK_DIR/mobile.re"
# The `go` filter's exclusions, as what they exclude.
filter_regexes "$CI" go | sed -n 's/^^!/^/p' > "$WORK_DIR/go_excluded.re"
[ -s "$WORK_DIR/swift.re" ] && echo "ok: swift filter parsed ($(wc -l < "$WORK_DIR/swift.re" | tr -d ' ') globs)" || note_fail "no swift filter in ci.yml"
[ -s "$WORK_DIR/go_input.re" ] && echo "ok: go_input filter parsed ($(wc -l < "$WORK_DIR/go_input.re" | tr -d ' ') globs)" || note_fail "no go_input filter in ci.yml"
# `every` is what the exclusions need, and it makes a second `mobile` line an
# "and": the filter is one glob.
[ "$(wc -l < "$WORK_DIR/mobile.re" | tr -d ' ')" = 1 ] && echo "ok: mobile filter parsed (1 glob)" || note_fail "the mobile filter in ci.yml is not one glob"
[ -s "$WORK_DIR/go_excluded.re" ] && echo "ok: go filter's exclusions parsed ($(wc -l < "$WORK_DIR/go_excluded.re" | tr -d ' ') globs)" || note_fail "no exclusions in ci.yml's go filter"
grep -qE "^ +- deleted\|renamed: '.*\*\.swift'$" "$CI" \
    && echo "ok: deleted/renamed Swift files reach Go (inventory guard)" \
    || note_fail "go_input lost its deleted|renamed Swift rule (internal/inventory checks Swift guard files exist)"

# The glob translation itself.
expect_match() { # expect_match <yes|no> <glob> <path>
    printf "            probe:\n              - '%s'\n" "$2" > "$WORK_DIR/probe.yml"
    filter_regexes "$WORK_DIR/probe.yml" probe > "$WORK_DIR/probe.re"
    if [ -z "$(printf '%s\n' "$3" | uncovered "$WORK_DIR/probe.re")" ]; then got=yes; else got=no; fi
    [ "$got" = "$1" ] && echo "ok: '$2' vs $3 → $1" || note_fail "glob '$2' vs $3: expected $1, got $got"
}
expect_match yes 'internal/{a,b/c}/testdata/**' internal/b/c/testdata/x/y.json
expect_match no 'internal/{a,b/c}/testdata/**' internal/b/testdata/x.json
expect_match yes 'WatchtowerMobile/*' WatchtowerMobile/Info.plist
expect_match no 'WatchtowerMobile/*' WatchtowerMobile/Sources/App.swift
expect_match yes 'cmd/code*.go' cmd/code_search.go
expect_match no 'cmd/code*.go' cmd/codex.go.txt
expect_match yes 'WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift' WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift

git ls-files > "$WORK_DIR/tracked"
SWIFT_TREES='^Watchtower(Desktop|Kit|Mobile)/'
# Prints the paths from stdin that a regex in file $1 matches.
covered() { # covered <regex-file>
    awk 'NR == FNR { re[++n] = $0; next }
         { for (i = 1; i <= n; i++) if ($0 ~ re[i]) { print; next } }' "$1" -
}

# 1. Swift tests → Go side.
SWIFT_TESTS=('WatchtowerDesktop/Tests/*.swift' 'WatchtowerKit/Tests/*.swift' 'WatchtowerMobile/Tests/*.swift'
    'WatchtowerInterface/Tests/*.swift' 'WatchtowerChat/Tests/*.swift' 'WatchtowerChatText/Tests/*.swift')
LIT_RE='"[^"[:space:]]*/[^"[:space:]]*"'
# named_files <pathspec>...: the tracked files those Swift tests name.
named_files() {
    { git grep -ohE "$LIT_RE" -- "$@" || true; } | tr -d '"' | sort -u > "$WORK_DIR/swift.lits"
    # "R <literal>": from a test that walks up to the repo root, where a
    # directory literal is a directory it reads, a leading ../ is the walk,
    # and a top-level name may be appended alone (.claude is a temp folder's).
    { git grep -lE '#filePath|[rR]epoRoot' -- "$@" || true; } \
        | while IFS= read -r f; do
            grep -ohE "$LIT_RE" "$f" || true
            { grep -ohE 'ppending(PathComponent)?\((path: |component: )?"[^"/\\]+"' "$f" || true; } \
                | sed 's/^[^"]*//' | grep -vxF '".claude"' || true
        done \
        | tr -d '"' | sed -E 's#^(\.\./)*#R #' | sort -u >> "$WORK_DIR/swift.lits"
    # The chat tests' goFixture(_ path) prepends internal/: its calls are the
    # paths, not the literal in its body (skipped below).
    { git grep -ohE 'Fixtures\.goFixture\("[^"]*"' -- "$@" || true; } \
        | sed -E 's#^[^"]*"([^"]*)"#R internal/\1#' | sort -u >> "$WORK_DIR/swift.lits"
    awk 'NR == FNR { tracked[$0] = 1; files[++n] = $0; next }
         {
             p = $0; interp = 0; root = 0
             if (substr(p, 1, 2) == "R ") { p = substr(p, 3); root = 1 }
             if (p == "internal/\\(path)") next
             i = index(p, "\\("); if (i > 0) { p = substr(p, 1, i - 1); interp = 1 }
             sub(/\/$/, "", p)
             if (p == "" || p ~ /^(\/|\.\.?\/)/) next
             if (!interp && (p in tracked)) { print p; next }
             if (interp || root || p ~ /(^|\/)testdata(\/|$)/)
                 for (k = 1; k <= n; k++)
                     if (index(files[k], p "/") == 1 || (interp && index(files[k], p) == 1)) print files[k]
         }' "$WORK_DIR/tracked" "$WORK_DIR/swift.lits" | sort -u
}
named_files "${SWIFT_TESTS[@]}" | grep -vE "$SWIFT_TREES" > "$WORK_DIR/swift.reads" || true
[ -s "$WORK_DIR/swift.reads" ] || note_fail "found no Go-side paths read by Swift tests (scanner broke?)"
missing="$(uncovered "$WORK_DIR/swift.re" < "$WORK_DIR/swift.reads")"
if [ -z "$missing" ]; then
    echo "ok: $(wc -l < "$WORK_DIR/swift.reads" | tr -d ' ') Go-side paths read by Swift tests are in the swift filter"
else
    note_fail "Swift tests read paths the swift filter misses — add them to the gate's scope.swift in ci.yml:"
    printf '  %s\n' $missing
fi

if hits="$(git grep -nE 'Fixtures\.goFixture\([^"]' -- "${SWIFT_TESTS[@]}")"; then
    note_fail "goFixture takes a path the scan cannot read — pass it as a literal:"
    printf '  %s\n' "$hits"
fi
hits="$({ git grep -hB1 -F '"internal/\(path)"' -- "${SWIFT_TESTS[@]}" || true; } | grep -vE '"internal/|static func goFixture\(_ path: String\)|^--$' || true)"
[ -z "$hits" ] || note_fail "a helper other than the chat tests' goFixture prepends internal/ — teach named_files its calls: $hits"

# Every tree is walked: each one names something outside itself.
for tests in "${SWIFT_TESTS[@]}"; do
    n="$(named_files "$tests" | grep -vc "^${tests%%/*}/" || true)"
    [ "$n" -gt 0 ] && echo "ok: $tests names $n repo files outside its tree" || note_fail "found no repo files named by $tests (scanner broke?)"
done

# The phone's tests → anywhere, against the Mobile App job's filter.
named_files 'WatchtowerMobile/Tests/*.swift' > "$WORK_DIR/mobile.reads"
grep -q '^internal/' "$WORK_DIR/mobile.reads" || note_fail "found no Go-side paths read by the phone's tests (scanner broke?)"
missing="$(uncovered "$WORK_DIR/mobile.re" < "$WORK_DIR/mobile.reads")"
if [ -z "$missing" ]; then
    echo "ok: $(wc -l < "$WORK_DIR/mobile.reads" | tr -d ' ') paths read by the phone's tests are in the mobile filter"
else
    note_fail "the phone's tests read paths the mobile filter misses — add them to its one glob in ci.yml:"
    printf '  %s\n' $missing
fi

# 2. Go tests → Swift trees and docs/ (both outside the `go` filter). Files
# whose repo-shaped paths are test data, not reads of the repo: reviewmap
# classifies diff paths; devpack looks for a path inside skill text; the
# others build the same names in a temp folder or pass one as a flag value.
# docscheck does read every document, in a job no filter skips (checked below).
GO_DATA_ONLY='^(internal/reviewmap/|internal/docscheck/|internal/devpack/workbench_flow_skill_test\.go|internal/specreview/inputs_test\.go|internal/planusage/nocredentials_test\.go|internal/watchman/source_git_test\.go|cmd/(workbench_test|workbench_resync_test|memory_test)\.go)'
{ git grep -HE '"[^"]*Watchtower(Desktop|Kit|Mobile|Chat|ChatText)|"(\.\./)*docs[/"]' -- '*_test.go' ':!docs/**' || true; } | grep -vE "$GO_DATA_ONLY" \
    | awk '{
        line = $0; sub(/^[^:]*:/, "", line)
        n = 0; s = line
        while (match(s, /"([^"\\]|\\.)*"/)) { lit[++n] = substr(s, RSTART + 1, RLENGTH - 2); s = substr(s, RSTART + RLENGTH) }
        path = ""; started = 0
        for (i = 1; i <= n; i++) {
            v = lit[i]
            if (!started) {
                if (match(v, /Watchtower(Desktop|Kit|Mobile|Chat|ChatText)[^ \\%]*/)) { path = substr(v, RSTART, RLENGTH); started = 1 }
                else if (v ~ /^(\.\.\/)*docs(\/[^ \\%]*)?$/) { path = v; sub(/^(\.\.\/)*/, "", path); started = 1 }
                continue
            }
            if (v ~ /^[A-Za-z0-9_.+-]+$/ && v != "..") path = path "/" v; else break
        }
        sub(/\/$/, "", path)
        if (path != "") print path
    }' | sort -u > "$WORK_DIR/go.lits"
{ git grep -ohE 'Watchtower(Desktop|Kit|Mobile|Chat|ChatText)/[A-Za-z0-9_./+-]*' -- 'scripts/tests/*.sh' ':!scripts/tests/test-ci-path-filters.sh' || true; } \
    | sed 's#/$##' | sort -u >> "$WORK_DIR/go.lits"
# A shell test's top-level *.md ("$ROOT/X.md"): the `go` filter skips those.
{ git grep -ohE '\$\{?[A-Z_]*ROOT\}?/[A-Za-z0-9_-]+\.md' -- 'scripts/tests/*.sh' ':!scripts/tests/test-ci-path-filters.sh' || true; } \
    | sed 's#.*/##' | sort -u | grep -xFf "$WORK_DIR/tracked" > "$WORK_DIR/notes.reads" || true
[ -s "$WORK_DIR/notes.reads" ] || note_fail "found no top-level *.md read by the shell tests (scanner broke?)"
missing="$(covered "$WORK_DIR/go_excluded.re" < "$WORK_DIR/notes.reads" | uncovered "$WORK_DIR/go_input.re")"
if [ -z "$missing" ]; then
    echo "ok: the top-level *.md the shell tests read are in the go_input filter"
else
    note_fail "shell tests read top-level files Go Test's filters miss — add them to the gate's scope.go_input in ci.yml:"
    printf '  %s\n' $missing
fi
# A Go package under docs/ (the guide, go:embed) is read by every importer.
{ git grep -ohE '"watchtower/docs/[A-Za-z0-9_/]+"' -- '*.go' ':!docs/**' || true; } \
    | tr -d '"' | sed 's#^watchtower/##' | sort -u >> "$WORK_DIR/go.lits"
awk 'NR == FNR { tracked[$0] = 1; files[++n] = $0; next }
     {
         p = $0
         while (p ~ /\//) {
             if (p in tracked) { print p; next }
             hit = 0
             for (k = 1; k <= n; k++) if (index(files[k], p "/") == 1) { print files[k]; hit = 1 }
             if (hit) next
             # docs/ paths are taken as written: a missing one is a name
             # in a temp folder, not a file to walk up from.
             if (p ~ /^docs\//) next
             sub(/\/[^\/]*$/, "", p)
         }
     }' "$WORK_DIR/tracked" "$WORK_DIR/go.lits" | sort -u > "$WORK_DIR/go.reads"
[ -s "$WORK_DIR/go.reads" ] || note_fail "found no Swift-tree paths read by Go tests (scanner broke?)"
grep -q '^docs/' "$WORK_DIR/go.reads" || note_fail "found no docs/ paths read by Go tests (scanner broke?)"
# docs/guide is Guide Check's (the `guide` filter): its importers below.
missing="$(grep -v '^docs/guide/' "$WORK_DIR/go.reads" | uncovered "$WORK_DIR/go_input.re")"
if [ -z "$missing" ]; then
    echo "ok: $(wc -l < "$WORK_DIR/go.reads" | tr -d ' ') Swift-tree and docs/ paths read by Go tests are in the go_input filter (or the guide's)"
else
    note_fail "Go tests read paths the go_input filter misses — add them to the gate's scope.go_input in ci.yml (or, for test data, to GO_DATA_ONLY):"
    printf '  %s\n' $missing
fi

# A guide-only PR runs only Guide Check: it must test every package that
# reads the guide's pages. cmd and internal/hub import only guide.Version.
guide_run="$(grep -E '^ +run: go test \./docs/guide/' "$CI" || true)"
[ -n "$guide_run" ] || note_fail "Guide Check's go test line not found in ci.yml"
for pkg in $({ git grep -l '"watchtower/docs/guide"' -- '*.go' ':!docs/**' || true; } | sed 's#/[^/]*$##' | sort -u); do
    case "$pkg" in cmd|internal/hub) continue ;; esac
    case "$guide_run" in
        *" ./$pkg/"*) echo "ok: Guide Check tests $pkg (reads the guide)" ;;
        *) note_fail "$pkg imports docs/guide but Guide Check does not test it — add ./$pkg/ to its go test line" ;;
    esac
done

# internal/docscheck reads the whole tree, so Docs Check must run whatever the
# change is: no filter's answer in its condition.
docs_guard() { # docs_guard <ci.yml>
    awk '/^  [a-z-]+:$/ { on = ($0 == "  docs-check:") } on' "$1" > "$WORK_DIR/docs-job"
    grep -qxF '        run: make docs-check' "$WORK_DIR/docs-job" \
        && grep -qxF "    if: needs.gate.outputs.run == 'true' && github.event_name != 'schedule'" "$WORK_DIR/docs-job"
}
if docs_guard "$CI"; then echo "ok: Docs Check runs on every change"; else note_fail "the docs-check job no longer runs make docs-check on every change"; fi
sed "/^  docs-check:/,/^    if:/ s/^    if: .*/& \&\& needs.gate.outputs.guide == 'true'/" "$CI" > "$WORK_DIR/mutant.yml"
if docs_guard "$WORK_DIR/mutant.yml"; then note_fail "a path filter on Docs Check went unnoticed"; else echo "ok: a path filter on Docs Check is caught"; fi

# 4. The Stream Deck's tests and the guide's links → anywhere.
# leaving <tree>: from "<file>:<relative path>" lines, the repo paths outside
# <tree> those name, resolved from the file's folder.
leaving() {
    awk -v tree="$1" '{
        i = index($0, ":"); n = split(substr($0, 1, i - 1), at, "/") - 1
        m = split(substr($0, i + 1), rel, "/")
        for (k = 1; k <= m; k++) { if (rel[k] == "..") n--; else if (rel[k] != "." && rel[k] != "") at[++n] = rel[k] }
        p = ""; for (k = 1; k <= n; k++) p = p (k > 1 ? "/" : "") at[k]
        if (p != "" && index(p "/", tree "/") != 1) print p
    }' | sort -u
}
# A literal cut at ${…}, or a folder, stands for every file it starts.
{ git grep -oE "['\"\`](\.\./)+[^'\"\`]*" -- 'streamdeck/test/*.js' || true; } \
    | sed -e "s/:['\"\`]/:/" -e 's/\${.*//' | leaving streamdeck \
    | awk 'NR == FNR { files[++n] = $0; next } { for (k = 1; k <= n; k++) if (index(files[k], $0) == 1) print files[k] }' \
        "$WORK_DIR/tracked" - | sort -u > "$WORK_DIR/deck.reads"
{ git grep -oE '\]\([^):[:space:]]+\.md' -- 'docs/guide/*.md' || true; } \
    | sed 's/:](/:/' | leaving docs/guide > "$WORK_DIR/guide.reads"
for job in deck guide; do
    filter_regexes "$CI" "$job" > "$WORK_DIR/$job.re"
    [ "$(wc -l < "$WORK_DIR/$job.re" | tr -d ' ')" = 1 ] || note_fail "the $job filter in ci.yml is not one glob"
    [ -s "$WORK_DIR/$job.reads" ] || note_fail "found nothing the $job job's tests read outside their tree (scanner broke?)"
    missing="$(uncovered "$WORK_DIR/$job.re" < "$WORK_DIR/$job.reads")"
    if [ -z "$missing" ]; then
        echo "ok: $(wc -l < "$WORK_DIR/$job.reads" | tr -d ' ') paths the $job job's tests read outside their tree are in its filter"
    else
        note_fail "the $job job's tests read paths its filter misses — add them to its one glob in ci.yml:"
        printf '  %s\n' $missing
    fi
done
# The scan reads '../a/b' literals. A path joined from a bare '..' chain, or
# one from the repo root (where make deck-test runs node), would escape it.
deck_unreadable() { # deck_unreadable <file>...
    grep -nE "['\"\`]\.\.(/\.\.)*/?['\"\`]|process\.cwd|['\"\`](internal|Watchtower[A-Za-z]*|docs|scripts|cmd)/" "$@" /dev/null
}
if hits="$(deck_unreadable streamdeck/test/*.js)"; then
    note_fail "a Stream Deck test builds a path the scan cannot read — write it as one '../…' literal that names the file:"
    printf '  %s\n' "$hits"
fi
while IFS= read -r line; do
    printf '%s\n' "$line" > "$WORK_DIR/deck-sample.js"
    if deck_unreadable "$WORK_DIR/deck-sample.js" > /dev/null; then echo "ok: a deck test's $line is refused"; else note_fail "a deck test's $line went unnoticed"; fi
done <<'SAMPLES'
fs.readFileSync('internal/x/y.json')
fs.readFileSync("WatchtowerKit/Tests/x.json")
path.join(__dirname, '../..', 'other.sql')
path.join(__dirname, '..', 'other.sql')
SAMPLES
echo "new URL('../../internal/db/schema.sql', import.meta.url)" > "$WORK_DIR/deck-sample.js"
if deck_unreadable "$WORK_DIR/deck-sample.js" > /dev/null; then note_fail "a readable '../…' literal in a deck test is refused"; fi

# The checks above can fail: drop one glob each and they must notice.
mutant() { # mutant <glob-to-drop> <filter> <reads-file> <label>
    grep -vF -e "- '$1'" "$CI" > "$WORK_DIR/mutant.yml"
    filter_regexes "$WORK_DIR/mutant.yml" "$2" > "$WORK_DIR/mutant.re"
    if [ -n "$(uncovered "$WORK_DIR/mutant.re" < "$3")" ]; then echo "ok: dropping '$1' is caught"; else note_fail "dropping '$1' from $2 went unnoticed ($4)"; fi
}
mutant 'docs/mdm/site.json' swift "$WORK_DIR/swift.reads" "Swift reads the MDM site table"
mutant 'WatchtowerKit/Tests/Fixtures/**' go_input "$WORK_DIR/go.reads" "Go reads the Kit fixtures"
mutant 'docs/inventory/**' go_input "$WORK_DIR/go.reads" "the inventory guard reads docs/inventory"
mutant 'THIRD_PARTY_NOTICES.md' go_input "$WORK_DIR/notes.reads" "the notices test reads the licence notices"
mutant 'internal/tower/{api,gen}/testdata/**' swift "$WORK_DIR/swift.reads" "the interface tests read the generator's golden"
# These filters are one glob each: drop a path inside it.
inner_mutant() { # inner_mutant <path-to-drop> <filter>
    awk -v drop="$1," -v key="            $2:" '
        /^            [a-z_]+:$/ { on = ($0 == key) }
        on && (i = index($0, drop)) { $0 = substr($0, 1, i - 1) substr($0, i + length(drop)) }
        { print }' "$CI" > "$WORK_DIR/mutant.yml"
    filter_regexes "$WORK_DIR/mutant.yml" "$2" > "$WORK_DIR/mutant.re"
    if [ -s "$WORK_DIR/mutant.re" ] && [ -n "$(uncovered "$WORK_DIR/mutant.re" < "$WORK_DIR/$2.reads")" ]; then
        echo "ok: dropping '$1' from $2 is caught"
    else
        note_fail "dropping '$1' from $2 went unnoticed"
    fi
}
inner_mutant 'internal/chatengine/testdata/**' mobile
inner_mutant 'internal/hub/slices/sources/testdata/**' mobile
inner_mutant 'internal/inboxfeed/testdata/**' mobile
inner_mutant 'internal/tower/api/testdata/MacLoadState.json' deck
inner_mutant 'internal/db/schema.sql' deck
inner_mutant 'WatchtowerKit/Tests/Fixtures/permissions/allow_block_cases.json' deck
inner_mutant 'docs/features/**' guide

# The guide links above are checked on a guide-only change only when Guide
# Check runs this script, and on a change of the script itself.
guide_guard() { # guide_guard <ci.yml>
    awk '/^  [a-z-]+:$/ { on = ($0 == "  guide-check:") } on' "$1" \
        | grep -qxF '        run: bash scripts/tests/test-ci-path-filters.sh'
}
if guide_guard "$CI"; then echo "ok: Guide Check runs this script"; else note_fail "Guide Check no longer runs scripts/tests/test-ci-path-filters.sh"; fi
grep -vxF '        run: bash scripts/tests/test-ci-path-filters.sh' "$CI" > "$WORK_DIR/mutant.yml"
if guide_guard "$WORK_DIR/mutant.yml"; then note_fail "dropping the Path filter guard step from Guide Check went unnoticed"; else echo "ok: dropping Guide Check's step is caught"; fi
[ -z "$(echo scripts/tests/test-ci-path-filters.sh | uncovered "$WORK_DIR/guide.re")" ] \
    || note_fail "the guide filter misses scripts/tests/test-ci-path-filters.sh, which Guide Check runs"

# The database-encryption goldens the Swift decode tests read (Stage 2's
# recovery answers; Stage 3's db encrypt, plaintext-copies and start-fresh
# answers). Pinned by name, not found by the literal scan: a decode test may
# build the folder's path in pieces, or may not have landed when the goldens
# do, and a golden change must still run Swift Test.
for d in recovery_answers db_encrypt_answers plaintext_copies_answers start_fresh_answers; do
    git ls-files "cmd/testdata/$d/" > "$WORK_DIR/goldens.$d"
    if [ ! -s "$WORK_DIR/goldens.$d" ]; then
        note_fail "cmd/testdata/$d/ has no tracked goldens — update this check"
        continue
    fi
    missing="$(uncovered "$WORK_DIR/swift.re" < "$WORK_DIR/goldens.$d")"
    [ -z "$missing" ] && echo "ok: cmd/testdata/$d/ is in the swift filter" || note_fail "cmd/testdata/$d/ misses the swift filter: $missing"
done
mutant 'cmd/testdata/**' swift "$WORK_DIR/goldens.plaintext_copies_answers" "Swift decodes the plaintext-copies goldens"

# The owner_asks payload guard (internal/db/ask_payload_guard_test.go, spec
# 2026-11-27 D18) walks every Swift source of the Desktop, the Kit and the
# phone — roots the literal scan above misses past the first on its line.
GUARD=internal/db/ask_payload_guard_test.go
for root in WatchtowerDesktop/Sources WatchtowerKit/Sources WatchtowerMobile; do
    grep -qF "\"../../$root\"" "$GUARD" || note_fail "$GUARD no longer names ../../$root — update this check"
done
git ls-files 'WatchtowerDesktop/Sources/*.swift' 'WatchtowerKit/Sources/*.swift' 'WatchtowerMobile/*.swift' \
    > "$WORK_DIR/guard.reads"
missing="$(uncovered "$WORK_DIR/go_input.re" < "$WORK_DIR/guard.reads")"
if [ -z "$missing" ]; then
    echo "ok: $(wc -l < "$WORK_DIR/guard.reads" | tr -d ' ') Swift sources the payload guard scans are in the go_input filter"
else
    note_fail "the payload guard scans Swift sources the go_input filter misses — add them to the gate's scope.go_input in ci.yml:"
    printf '  %s\n' $missing | head -20
fi
mutant 'WatchtowerKit/Sources/**' go_input "$WORK_DIR/guard.reads" "the payload guard scans the Kit's Swift"
mutant 'WatchtowerMobile/**/*.swift' go_input "$WORK_DIR/guard.reads" "the payload guard scans the phone's Swift"

# The credential scan (internal/planusage/nocredentials_test.go) globs
# */Sources, which no literal names: every such tree the `go` filter skips.
SCAN=internal/planusage/nocredentials_test.go
grep -qF 'filepath.Glob(filepath.Join(root, "*", "Sources"))' "$SCAN" || note_fail "$SCAN no longer globs */Sources — update this check"
git ls-files ':(glob)*/Sources/**/*.swift' | covered "$WORK_DIR/go_excluded.re" > "$WORK_DIR/scan.reads"
[ -s "$WORK_DIR/scan.reads" ] || note_fail "found no */Sources tree outside the go filter (scanner broke?)"
missing="$(uncovered "$WORK_DIR/go_input.re" < "$WORK_DIR/scan.reads")"
if [ -z "$missing" ]; then
    echo "ok: $(wc -l < "$WORK_DIR/scan.reads" | tr -d ' ') Swift sources the credential scan reads are in the go_input filter"
else
    note_fail "the credential scan reads Swift sources the go_input filter misses — add their trees to the gate's scope.go_input in ci.yml:"
    printf '  %s\n' $missing | head -20
fi
mutant 'WatchtowerChat/Sources/**' go_input "$WORK_DIR/scan.reads" "the credential scan reads the chat UI's Swift"
mutant 'WatchtowerChatText/Sources/**' go_input "$WORK_DIR/scan.reads" "the credential scan reads the chat text's Swift"

# make gen-agents writes the chat's sign-in commands outside the trees the
# `go` filter covers: a hand edit must still reach Go's stale check.
SIGN_IN=WatchtowerChatText/Sources/WatchtowerChatText/SignInCommands.generated.swift
git ls-files "$SIGN_IN" > "$WORK_DIR/signin.reads"
[ -s "$WORK_DIR/signin.reads" ] || note_fail "$SIGN_IN is not tracked — update this check"
missing="$(uncovered "$WORK_DIR/go_input.re" < "$WORK_DIR/signin.reads")"
[ -z "$missing" ] && echo "ok: the generated sign-in commands are in the go_input filter" || note_fail "$SIGN_IN misses the go_input filter"
mutant 'WatchtowerChatText/Sources/**' go_input "$WORK_DIR/signin.reads" "the stale check covers the generated sign-in commands"

# 3. Swift tests that build Go code. Each one's packages are mapped by hand.
builders="$({ git grep -lE '"/go"|env go|"go", *"(build|run|test|list|vet|generate)"' -- "${SWIFT_TESTS[@]}" || true; } | sed 's#.*/##' | sort | tr '\n' ' ')"
if [ "$builders" = "CodeNavRealCLITests.swift GoInteropHelper.swift " ]; then
    echo "ok: the Swift tests that build Go code are the two the swift filter maps"
else
    note_fail "Swift tests that run a Go toolchain changed (got: $builders) — map what the new one builds into scope.swift and update this list"
fi
if pkgs="$(GOTOOLCHAIN=local GOFLAGS=-mod=readonly go list -deps ./internal/codeindex/... ./internal/codesearch ./internal/codewalk ./internal/sqlcipher/cmd/interop 2>/dev/null)"; then
    missing="$(printf '%s\n' "$pkgs" | sed -n 's#^watchtower/##p' | sed 's#$#/x.go#' | uncovered "$WORK_DIR/swift.re")"
    if [ -z "$missing" ]; then
        echo "ok: the Go packages the Swift tests build are in the swift filter"
    else
        note_fail "Go packages built by Swift tests are missing from scope.swift:"
        printf '  %s\n' $missing
    fi
else
    echo "skip: no Go toolchain that loads the module — package deps of the Swift-built Go code unchecked"
fi

if [ "$FAILURES" -gt 0 ]; then
    echo "test-ci-path-filters: $FAILURES failure(s)"
    exit 1
fi
echo "test-ci-path-filters: all ok"
