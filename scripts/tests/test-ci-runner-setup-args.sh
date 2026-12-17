#!/bin/bash
# Tests for scripts/ci-runner/setup-mac-runner.sh's argument handling. Only
# --help and arguments the script refuses are run: each case stops before
# the platform checks, gh and sudo, so nothing on the machine changes.
#
# Covers:
#   - --help documents --org and --runnergroup and exits 0
#   - --org / --runnergroup / --repo / --xcode without a value or with an
#     empty one → refused
#   - --runnergroup without --org → refused
#   - --repo that is not OWNER/NAME (../x, ./x, a leading hyphen, a bad
#     character), --org with a slash or a dot → refused
#   - --repo whose owner is not --org → refused (case-insensitive match ok)
#   - --move without --org or --repo → refused
#   - an unknown argument → refused
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SETUP="$SCRIPT_DIR/../ci-runner/setup-mac-runner.sh"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

if ! bash -n "$SETUP"; then
    echo "FAIL: setup-mac-runner.sh does not parse"
    exit 1
fi

# The stubs fail loudly if a case ever gets past the argument checks.
TMP="$(mktemp -d "${TMPDIR:-/tmp}/ci-runner-setup-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
for tool in sudo gh uname id; do
    printf '#!/bin/sh\necho "reached %s" >&2\nexit 97\n' "$tool" > "$TMP/bin/$tool"
    chmod +x "$TMP/bin/$tool"
done

# refused <label> <want message> <args...>
refused() {
    local label=$1 want=$2 out rc=0
    shift 2
    out=$(PATH="$TMP/bin:$PATH" bash "$SETUP" "$@" 2>&1) || rc=$?
    if [ "$rc" -ne 1 ]; then
        note_fail "$label: exit $rc, want 1 ($out)"
    elif [[ "$out" == *reached* ]]; then
        note_fail "$label: got past the argument checks ($out)"
    elif [[ "$out" != *"$want"* ]]; then
        note_fail "$label: '$out' lacks '$want'"
    else
        echo "ok: $label — $out"
    fi
}

help=$(PATH="$TMP/bin:$PATH" bash "$SETUP" --help 2>&1) || note_fail "--help exited non-zero"
for want in "--org ORG" "--runnergroup" "--repo" "--move"; do
    [[ "$help" == *"$want"* ]] || note_fail "--help lacks '$want'"
done
[[ "$help" != *reached* ]] || note_fail "--help got past the argument checks"
echo "ok: --help"

refused "--org without a value" "--org needs a value" --org
refused "--runnergroup without a value" "--runnergroup needs a value" --org acme --runnergroup
refused "--repo without a value" "--repo needs a value" --repo
refused "--runnergroup without --org" "--runnergroup needs --org" --runnergroup ci
refused "--repo without a slash" "--repo must be OWNER/NAME" --repo acme
refused "--repo with two slashes" "--repo must be OWNER/NAME" --repo acme/repo/x
refused "--repo with an empty name" "--repo must be OWNER/NAME" --repo acme/
refused "--org with a slash" "--org must be an organization name" --org acme/repo
refused "an unknown argument" "unknown argument: --orgs" --orgs acme
refused "empty --org" "--org needs a value" --org ""
refused "empty --runnergroup" "--runnergroup needs a value" --org acme --runnergroup ""
refused "empty --repo" "--repo needs a value" --repo ""
refused "empty --xcode" "--xcode needs a value" --xcode ""
refused "--repo ../x" "--repo must be OWNER/NAME" --repo ../x
refused "--repo ./x" "--repo must be OWNER/NAME" --repo ./x
refused "--repo acme/.." "--repo must be OWNER/NAME" --repo acme/..
refused "--repo with a leading hyphen" "--repo must be OWNER/NAME" --repo -acme/repo
refused "--repo with a bad character" "--repo must be OWNER/NAME" --repo 'acme/re po'
refused "--org with a dot" "--org must be an organization name" --org acme.io
refused "--repo outside --org" "is not in organization acme" --org acme --repo other/repo
refused "--move without a target" "--move needs --org or --repo" --move

# Accepted combinations get past the argument checks to the platform check
# (the uname stub), and no further.
accepted() {
    local label=$1 out rc=0
    shift
    out=$(PATH="$TMP/bin:$PATH" bash "$SETUP" "$@" 2>&1) || rc=$?
    if [[ "$out" == *"reached uname"* ]]; then
        echo "ok: $label accepted"
    else
        note_fail "$label: refused or went past the platform check (exit $rc: $out)"
    fi
}
accepted "--repo with dots and underscores" --repo acme/.github_x-1
accepted "--org with a matching --repo, other case" --org Acme --repo acme/repo
accepted "--org --move" --org acme --move
accepted "--repo --move" --repo acme/repo --move

if [ "$FAILURES" -gt 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "all setup-mac-runner argument tests passed"
