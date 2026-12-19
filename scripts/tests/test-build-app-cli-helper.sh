#!/bin/bash
# Tests for the CLI helper bundle in scripts/build-app.sh (database
# encryption Stage 2, spec §5.3): the CLI ships as
# Contents/Helpers/Watchtower CLI.app, signed with the app's provisioning
# profile and the app's keychain access group, so it can read the database
# key from the data protection keychain without a prompt.
#
# Extracts the provision-profile-check, cli-helper, app-codesign and cli-zip
# blocks verbatim (BEGIN/END markers) and the cli-link block of
# scripts/install.sh, and runs them against a stubbed `security`, `codesign`
# and `xcrun` — no keychain, no real signature, no notarization, no app build.
#
# Covers:
#   - the layout: the helper's Info.plist (bundle id, executable, LSUIElement,
#     this build's version), its executable, and Contents/MacOS/watchtower as
#     a relative symlink into it; watchtower-ocr stays in Contents/MacOS
#   - the signing order (frameworks, the helper's executable, the helper
#     bundle with --identifier watchtower, the bridge, the app), with
#     entitlements on the helper only on the real-identity branch with a
#     profile; the profile is embedded in the helper there and nowhere else
#   - the merged CLI entitlements: the profile's application identifier and
#     team, keychain-access-groups = [<app id>], and nothing else; the app's
#     copy gains the same group; the repo's file carries no team id
#   - a profile whose keychain-access-groups does not cover the app id fails
#     the build before anything is signed
#   - the CLI zip holds "Watchtower CLI.app", stapled, on the notarized branch
#   - install.sh links the helper's executable; an old link to
#     Contents/MacOS/watchtower still reaches it
set -euo pipefail

# PlistBuddy, plutil and ditto exist only on macOS; CI runs the script tests
# on Linux.
if [ "$(uname -s)" != "Darwin" ]; then
    echo "skip: CLI helper tests need macOS (PlistBuddy, plutil, ditto)"
    exit 0
fi

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPTS="$SCRIPT_DIR/.."
BUILD_APP="$SCRIPTS/build-app.sh"
INSTALL_SH="$SCRIPTS/install.sh"
BASE_ENT="$SCRIPTS/Watchtower.entitlements"
CLOUD_ENT="$SCRIPTS/Watchtower-cloud.entitlements"
CLI_ENT="$SCRIPTS/WatchtowerCLI.entitlements"
CONTAINER="iCloud.com.aiwatchtowers.watchtower"
BUNDLE_ID="com.watchtower.desktop"
TEAM="ACME000001"
HELPER_REL="Contents/Helpers/Watchtower CLI.app"
LINK_TARGET="../Helpers/Watchtower CLI.app/Contents/MacOS/watchtower"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

# check <label> <got> <want> — exact match.
check_eq() {
    if [ "$2" = "$3" ]; then
        echo "ok: $1"
    else
        note_fail "$1"
        printf '  want: %s\n  got:  %s\n' "$3" "$2"
    fi
}

# check <label> <haystack> <needle>
check() {
    case "$2" in
        *"$3"*) echo "ok: $1" ;;
        *)
            note_fail "$1"
            printf '  wanted substring: %s\n  got:\n%s\n' "$3" "$2"
            ;;
    esac
}

# check_absent <label> <haystack> <needle>
check_absent() {
    case "$2" in
        *"$3"*)
            note_fail "$1"
            printf '  unexpected substring: %s\n  got:\n%s\n' "$3" "$2"
            ;;
        *) echo "ok: $1" ;;
    esac
}

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT

extract() { # extract <file> <block>
    sed -n "/# BEGIN $2/,/# END $2/p" "$1" > "$WORK_DIR/$2.sh"
    if [ ! -s "$WORK_DIR/$2.sh" ]; then
        echo "FAIL: block '$2' not found in $(basename "$1") — markers moved?"
        exit 1
    fi
}
extract "$BUILD_APP" provision-profile-check
extract "$BUILD_APP" cli-helper
extract "$BUILD_APP" app-codesign
extract "$BUILD_APP" cli-zip
extract "$INSTALL_SH" cli-link

STUB_DIR="$WORK_DIR/stub"
mkdir -p "$STUB_DIR"
CODESIGN_LOG="$WORK_DIR/codesign.log"
XCRUN_LOG="$WORK_DIR/xcrun.log"
APP_ENT_COPY="$WORK_DIR/app.entitlements"
CLI_ENT_COPY="$WORK_DIR/cli.entitlements"
# codesign: records its argv, and keeps a copy of the entitlements the app
# and the helper bundle were signed with.
cat > "$STUB_DIR/codesign" <<EOF
#!/bin/bash
printf '%s\n' "codesign \$*" >> "$CODESIGN_LOG"
ent=""
prev=""
for a in "\$@"; do
    [ "\$prev" = "--entitlements" ] && ent="\$a"
    prev="\$a"
done
case "\${!#}" in
    *"/Watchtower CLI.app") [ -n "\$ent" ] && cp "\$ent" "$CLI_ENT_COPY" ;;
    *Watchtower.app) [ -n "\$ent" ] && cp "\$ent" "$APP_ENT_COPY" ;;
esac
exit 0
EOF
cat > "$STUB_DIR/security" <<'EOF'
#!/bin/bash
[ "$1 $2 $3" = "cms -D -i" ] || { echo "unexpected security call: $*" >&2; exit 2; }
cat "$4"
EOF
cat > "$STUB_DIR/xcrun" <<EOF
#!/bin/bash
printf '%s\n' "xcrun \$*" >> "$XCRUN_LOG"
exit 0
EOF
chmod +x "$STUB_DIR/codesign" "$STUB_DIR/security" "$STUB_DIR/xcrun"

# make_profile <path> <keychain-access-groups value(s), or "none">
make_profile() {
    local path="$1" groups=""
    shift
    if [ "$1" != "none" ]; then
        groups="<key>keychain-access-groups</key><array>"
        for g in "$@"; do groups="$groups<string>$g</string>"; done
        groups="$groups</array>"
    fi
    cat > "$path" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Name</key><string>Acme profile</string>
    <key>Entitlements</key>
    <dict>
        <key>com.apple.application-identifier</key><string>$TEAM.$BUNDLE_ID</string>
        <key>com.apple.developer.team-identifier</key><string>$TEAM</string>
        <key>com.apple.developer.icloud-container-identifiers</key><array><string>$CONTAINER</string></array>
        <key>com.apple.developer.icloud-services</key><array><string>CloudKit</string></array>
        <key>com.apple.developer.icloud-container-environment</key><array><string>Production</string></array>
        <key>com.apple.developer.aps-environment</key><string>production</string>
        $groups
    </dict>
</dict>
</plist>
EOF
}

PROFILE="$WORK_DIR/acme.provisionprofile"
make_profile "$PROFILE" "$TEAM.*"
IDENTITY="Developer ID Application: Acme Corp ($TEAM)"

# new_stage — a fresh staged app with the built CLI, the OCR helper and one
# framework; sets STAGE_DIR and APP_BUNDLE.
new_stage() {
    STAGE_DIR="$WORK_DIR/stage-$RANDOM$RANDOM"
    APP_BUNDLE="$STAGE_DIR/Watchtower.app"
    mkdir -p "$APP_BUNDLE/Contents/MacOS" "$APP_BUNDLE/Contents/Frameworks/SQLCipher.framework"
    printf 'go cli' > "$STAGE_DIR/watchtower"
    printf 'ocr' > "$APP_BUNDLE/Contents/MacOS/watchtower-ocr"
    chmod +x "$STAGE_DIR/watchtower" "$APP_BUNDLE/Contents/MacOS/watchtower-ocr"
}

# run_blocks <sign identity> <profile path or empty> <blocks...> — runs the
# named blocks in order in one subshell, over the current stage.
run_blocks() {
    local identity="$1" profile="$2"
    shift 2
    : > "$CODESIGN_LOG"
    : > "$XCRUN_LOG"
    rm -f "$APP_ENT_COPY" "$CLI_ENT_COPY"
    local rc=0
    # shellcheck disable=SC2034 # read by the sourced snippets
    (
        PATH="$STUB_DIR:$PATH"
        PROJECT_ROOT="$WORK_DIR"
        SCRIPT_DIR="$SCRIPTS"
        ENTITLEMENTS="$BASE_ENT"
        ENTITLEMENTS_CLOUD="$CLOUD_ENT"
        CLI_ENTITLEMENTS="$CLI_ENT"
        SIGN_IDENTITY="$identity"
        WATCHTOWER_PROVISION_PROFILE="$profile"
        ADHOC_REASON="test reason"
        TIMESTAMP_FLAG=""
        VERSION="v1.2.3"
        FLAVOR_SUFFIX=""
        NOTARIZE_PROFILE="${NOTARIZE:-}"
        BRIDGE_APP="$APP_BUNDLE/Contents/Helpers/WatchtowerCloudBridge.app"
        # Set by cli-helper in build-app.sh; here too, for a block run alone.
        CLI_HELPER_APP="$APP_BUNDLE/$HELPER_REL"
        # shellcheck disable=SC2329 # called by the app-codesign snippet
        sign_bridge() { printf '%s\n' "sign_bridge" >> "$CODESIGN_LOG"; }
        set -euo pipefail
        cd "$STAGE_DIR"
        for block in "$@"; do
            # shellcheck disable=SC1090
            . "$WORK_DIR/$block.sh"
        done
    ) 2>&1 || rc=$?
    return "$rc"
}

pb() { /usr/libexec/PlistBuddy -c "Print :$1" "$2" 2>/dev/null || echo "<missing>"; }

# --- 1. Layout ---------------------------------------------------------------
new_stage
run_blocks "-" "" cli-helper > /dev/null
HELPER="$APP_BUNDLE/$HELPER_REL"
check_eq "the helper's executable is the built CLI" \
    "$(cat "$HELPER/Contents/MacOS/watchtower" 2>/dev/null || true)" "go cli"
if [ -x "$HELPER/Contents/MacOS/watchtower" ]; then
    echo "ok: the helper's executable is executable"
else
    note_fail "the helper's executable is executable"
fi
INFO="$HELPER/Contents/Info.plist"
if plutil -lint "$INFO" > /dev/null 2>&1; then
    echo "ok: the helper's Info.plist is a valid plist"
else
    note_fail "the helper's Info.plist is a valid plist"
fi
check_eq "Info.plist: CFBundleIdentifier" "$(pb CFBundleIdentifier "$INFO")" "com.watchtower.desktop.cli"
check_eq "Info.plist: CFBundleExecutable" "$(pb CFBundleExecutable "$INFO")" "watchtower"
check_eq "Info.plist: LSUIElement" "$(pb LSUIElement "$INFO")" "true"
check_eq "Info.plist: CFBundlePackageType" "$(pb CFBundlePackageType "$INFO")" "APPL"
check_eq "Info.plist: CFBundleShortVersionString is this build's" "$(pb CFBundleShortVersionString "$INFO")" "1.2.3"
check_eq "Info.plist: CFBundleVersion is this build's" "$(pb CFBundleVersion "$INFO")" "1.2.3"
check_absent "Info.plist: no placeholder left" "$(cat "$INFO")" "@"
LINK="$APP_BUNDLE/Contents/MacOS/watchtower"
if [ -L "$LINK" ]; then
    echo "ok: Contents/MacOS/watchtower is a symlink"
else
    note_fail "Contents/MacOS/watchtower is a symlink"
fi
check_eq "the symlink's target is relative, into the helper" "$(readlink "$LINK" || true)" "$LINK_TARGET"
check_eq "the symlink reaches the helper's executable" "$(cat "$LINK" 2>/dev/null || true)" "go cli"
if [ -f "$APP_BUNDLE/Contents/MacOS/watchtower-ocr" ] && [ ! -L "$APP_BUNDLE/Contents/MacOS/watchtower-ocr" ]; then
    echo "ok: watchtower-ocr stays a file in Contents/MacOS"
else
    note_fail "watchtower-ocr stays a file in Contents/MacOS"
fi
if [ -e "$HELPER/Contents/embedded.provisionprofile" ]; then
    note_fail "the layout block embeds no profile (app-codesign does, on the signed branch)"
else
    echo "ok: the layout block embeds no profile"
fi

# The block replaces the old copy into Contents/MacOS, and runs after the
# CLI is built and before anything is signed.
# shellcheck disable=SC2016 # the literal variables are the point
if grep -qE '^cp "\$STAGE_DIR/watchtower" "\$APP_BUNDLE/Contents/MacOS/watchtower"' "$BUILD_APP"; then
    note_fail "build-app.sh no longer copies the CLI into Contents/MacOS"
else
    echo "ok: build-app.sh no longer copies the CLI into Contents/MacOS"
fi
HELPER_LINE=$(grep -n '# BEGIN cli-helper' "$BUILD_APP" | cut -d: -f1)
GOBUILD_LINE=$(grep -nE '^[[:space:]]*([A-Z_]+=[^ ]+ )*go build' "$BUILD_APP" | head -1 | cut -d: -f1)
SIGN_LINE=$(grep -n '# BEGIN app-codesign' "$BUILD_APP" | cut -d: -f1)
if [ "$HELPER_LINE" -gt "$GOBUILD_LINE" ] && [ "$HELPER_LINE" -lt "$SIGN_LINE" ]; then
    echo "ok: cli-helper runs between the go build and app-codesign"
else
    note_fail "cli-helper (line $HELPER_LINE) runs between the go build ($GOBUILD_LINE) and app-codesign ($SIGN_LINE)"
fi

# --- 2. Real identity + profile: order, identifier, entitlements -------------
new_stage
OUT=$(run_blocks "$IDENTITY" "$PROFILE" provision-profile-check cli-helper app-codesign) || note_fail "signed build ran: $OUT"
HELPER="$APP_BUNDLE/$HELPER_REL"

# line_of <pattern> — the first codesign-log line matching the ERE.
line_of() { grep -nE "$1" "$CODESIGN_LOG" | head -1 | cut -d: -f1; }
FW=$(line_of 'SQLCipher\.framework$')
EXE=$(line_of 'Watchtower CLI\.app/Contents/MacOS/watchtower$')
BUNDLE=$(line_of 'Watchtower CLI\.app$')
BRIDGE=$(line_of '^sign_bridge$')
APP=$(line_of 'Watchtower\.app$')
if [ -n "$FW" ] && [ -n "$EXE" ] && [ -n "$BUNDLE" ] && [ -n "$BRIDGE" ] && [ -n "$APP" ] \
    && [ "$FW" -lt "$EXE" ] && [ "$EXE" -lt "$BUNDLE" ] && [ "$BUNDLE" -lt "$BRIDGE" ] && [ "$BRIDGE" -lt "$APP" ]; then
    echo "ok: signing order is frameworks, helper executable, helper bundle, bridge, app"
else
    note_fail "signing order is frameworks, helper executable, helper bundle, bridge, app (got fw=$FW exe=$EXE bundle=$BUNDLE bridge=$BRIDGE app=$APP)"
    cat "$CODESIGN_LOG"
fi
BUNDLE_SIGN=$(sed -n "${BUNDLE:-1}p" "$CODESIGN_LOG")
check "the helper bundle is signed with --identifier watchtower" "$BUNDLE_SIGN" "--identifier watchtower"
check "the helper bundle is signed with the hardened runtime" "$BUNDLE_SIGN" "--options runtime"
check "the helper bundle is signed with the real identity" "$BUNDLE_SIGN" "--sign $IDENTITY"
check "the helper bundle is signed with the merged CLI entitlements" "$BUNDLE_SIGN" "--entitlements"
check_absent "the helper bundle is never signed with the repo's placeholder file" "$BUNDLE_SIGN" "$CLI_ENT"
check_absent "the helper executable is signed without entitlements" "$(sed -n "${EXE:-1}p" "$CODESIGN_LOG")" "--entitlements"
check_absent "nothing signs the compatibility symlink" "$(cat "$CODESIGN_LOG")" "Watchtower.app/Contents/MacOS/watchtower "
if cmp -s "$PROFILE" "$HELPER/Contents/embedded.provisionprofile"; then
    echo "ok: the app's profile is embedded in the helper"
else
    note_fail "the app's profile is embedded in the helper"
fi

# --- 3. The merged entitlements ----------------------------------------------
check_eq "CLI entitlements: application-identifier from the profile" \
    "$(pb com.apple.application-identifier "$CLI_ENT_COPY")" "$TEAM.$BUNDLE_ID"
check_eq "CLI entitlements: team-identifier from the profile" \
    "$(pb com.apple.developer.team-identifier "$CLI_ENT_COPY")" "$TEAM"
check_eq "CLI entitlements: keychain-access-groups[0] is the app id" \
    "$(pb keychain-access-groups:0 "$CLI_ENT_COPY")" "$TEAM.$BUNDLE_ID"
check_eq "CLI entitlements: exactly one keychain access group" \
    "$(pb keychain-access-groups:1 "$CLI_ENT_COPY")" "<missing>"
CLI_KEYS=$(/usr/libexec/PlistBuddy -c 'Print' "$CLI_ENT_COPY" 2>/dev/null | sed -nE 's/^    ([^ ]+) = .*/\1/p' | sort | tr '\n' ' ')
check_eq "CLI entitlements: only the three keys" "$CLI_KEYS" \
    "com.apple.application-identifier com.apple.developer.team-identifier keychain-access-groups "
check_eq "app entitlements: keychain-access-groups[0] is the app id" \
    "$(pb keychain-access-groups:0 "$APP_ENT_COPY")" "$TEAM.$BUNDLE_ID"
check_eq "app entitlements: exactly one keychain access group" \
    "$(pb keychain-access-groups:1 "$APP_ENT_COPY")" "<missing>"
check_eq "app entitlements: the container is kept" \
    "$(pb com.apple.developer.icloud-container-identifiers:0 "$APP_ENT_COPY")" "$CONTAINER"

if plutil -lint "$CLI_ENT" > /dev/null 2>&1; then
    echo "ok: the repo's CLI entitlements are a valid plist"
else
    note_fail "the repo's CLI entitlements are a valid plist"
fi
REPO_KEYS=$(/usr/libexec/PlistBuddy -c 'Print' "$CLI_ENT" 2>/dev/null | sed -nE 's/^    ([^ ]+) = .*/\1/p' | tr '\n' ' ')
check_eq "the repo's CLI entitlements hold only keychain-access-groups" "$REPO_KEYS" "keychain-access-groups "
REPO_GROUP=$(pb keychain-access-groups:0 "$CLI_ENT")
check "the repo's keychain group is a placeholder for the app id" "$REPO_GROUP" "$BUNDLE_ID"
if printf '%s' "$REPO_GROUP" | grep -qE '^[A-Z0-9]{10}\.'; then
    note_fail "the repo's keychain group carries no team id (got $REPO_GROUP)"
else
    echo "ok: the repo's keychain group carries no team id"
fi
check_eq "the repo's cloud entitlements carry no keychain group" \
    "$(pb keychain-access-groups "$CLOUD_ENT")" "<missing>"

# A profile that grants the app id itself (no wildcard) covers it too.
make_profile "$WORK_DIR/exact.provisionprofile" "$TEAM.$BUNDLE_ID"
new_stage
if run_blocks "$IDENTITY" "$WORK_DIR/exact.provisionprofile" provision-profile-check > /dev/null; then
    echo "ok: a profile granting exactly <app id> passes"
else
    note_fail "a profile granting exactly <app id> passes"
fi

# --- 4. Profiles that do not cover the group fail before signing -------------
# expect_group_fail <label> <keychain-access-groups...>
expect_group_fail() {
    local label="$1" rc=0 out
    shift
    make_profile "$WORK_DIR/bad.provisionprofile" "$@"
    new_stage
    out=$(run_blocks "$IDENTITY" "$WORK_DIR/bad.provisionprofile" provision-profile-check cli-helper app-codesign) || rc=$?
    if [ "$rc" -ne 0 ]; then
        echo "ok: $label fails the build"
    else
        note_fail "$label fails the build (got rc=0)"
    fi
    check "$label: error names the keychain access group" "$out" "keychain-access-groups"
    check_absent "$label: error carries no team id" "$out" "$TEAM.$BUNDLE_ID"
    check_absent "$label: nothing signed" "$(cat "$CODESIGN_LOG")" "codesign"
}
expect_group_fail "a profile without keychain-access-groups" none
expect_group_fail "a profile whose group is another team's" "OTHER00001.*"
expect_group_fail "a profile whose group is another app" "$TEAM.com.example.other"

# --- 5. Ad-hoc and no-profile branches: no entitlements on the helper --------
new_stage
OUT=$(run_blocks "-" "$PROFILE" provision-profile-check cli-helper app-codesign) || note_fail "ad-hoc build ran: $OUT"
HELPER_LINES=$(grep 'Watchtower CLI\.app' "$CODESIGN_LOG" || true)
check "ad-hoc: the helper bundle is signed ad-hoc" "$(grep 'Watchtower CLI\.app$' "$CODESIGN_LOG" || true)" "--sign -"
check "ad-hoc: the helper bundle keeps --identifier watchtower" "$(grep 'Watchtower CLI\.app$' "$CODESIGN_LOG" || true)" "--identifier watchtower"
check_absent "ad-hoc: the helper gets no entitlements" "$HELPER_LINES" "--entitlements"
if [ -e "$APP_BUNDLE/$HELPER_REL/Contents/embedded.provisionprofile" ]; then
    note_fail "ad-hoc: no profile embedded in the helper"
else
    echo "ok: ad-hoc: no profile embedded in the helper"
fi

new_stage
OUT=$(run_blocks "$IDENTITY" "" provision-profile-check cli-helper app-codesign) || note_fail "no-profile build ran: $OUT"
check_absent "no profile: the helper gets no entitlements" "$(grep 'Watchtower CLI\.app' "$CODESIGN_LOG" || true)" "--entitlements"
check "no profile: the helper is still signed with --identifier watchtower" \
    "$(grep 'Watchtower CLI\.app$' "$CODESIGN_LOG" || true)" "--identifier watchtower"
check "no profile: the build says the CLI has no keychain access" "$OUT" "CLI helper signed without a keychain access group"
if [ -e "$APP_BUNDLE/$HELPER_REL/Contents/embedded.provisionprofile" ]; then
    note_fail "no profile: nothing embedded in the helper"
else
    echo "ok: no profile: nothing embedded in the helper"
fi

# --- 6. The CLI zip ----------------------------------------------------------
new_stage
run_blocks "-" "" cli-helper > /dev/null
OUT=$(NOTARIZE="example-profile" run_blocks "$IDENTITY" "" cli-zip) || note_fail "cli-zip ran: $OUT"
ZIP="$STAGE_DIR/Watchtower-CLI-v1.2.3-arm64.zip"
if [ -f "$ZIP" ]; then
    echo "ok: the CLI zip is written under the unchanged asset name"
    ENTRIES=$(zipinfo -1 "$ZIP")
    check "the zip holds the helper's executable" "$ENTRIES" "Watchtower CLI.app/Contents/MacOS/watchtower"
    check "the zip holds the helper's Info.plist" "$ENTRIES" "Watchtower CLI.app/Contents/Info.plist"
    check_absent "the zip holds nothing of the outer app" "$ENTRIES" "Watchtower.app"
    if printf '%s\n' "$ENTRIES" | grep -qv '^Watchtower CLI\.app/'; then
        note_fail "every zip entry sits under Watchtower CLI.app/"
    else
        echo "ok: every zip entry sits under Watchtower CLI.app/"
    fi
else
    note_fail "the CLI zip is written under the unchanged asset name"
fi
STAPLE=$(grep 'stapler staple' "$XCRUN_LOG" || true)
check "the zipped helper is stapled" "$STAPLE" "Watchtower CLI.app"
check_absent "the helper inside the app is left as notarized (a copy is stapled)" "$STAPLE" "$HELPER_REL"
check_eq "the app's helper keeps its layout after the zip" \
    "$(cat "$APP_BUNDLE/$HELPER_REL/Contents/MacOS/watchtower" 2>/dev/null || true)" "go cli"

new_stage
run_blocks "-" "" cli-helper > /dev/null
OUT=$(NOTARIZE="" run_blocks "-" "" cli-zip) || note_fail "ad-hoc cli-zip ran: $OUT"
if ls "$STAGE_DIR"/Watchtower-CLI-*.zip > /dev/null 2>&1 || [ -s "$XCRUN_LOG" ]; then
    note_fail "the ad-hoc branch makes no CLI zip and staples nothing"
else
    echo "ok: the ad-hoc branch makes no CLI zip and staples nothing"
fi

# --- 7. install.sh -----------------------------------------------------------
new_stage
run_blocks "-" "" cli-helper > /dev/null
INSTALL_DIR_T="$WORK_DIR/Applications"
mkdir -p "$INSTALL_DIR_T"
cp -R "$APP_BUNDLE" "$INSTALL_DIR_T/"
CLI_LINK_T="$WORK_DIR/usr-local-bin/watchtower"
OUT=$(
    INSTALL_DIR="$INSTALL_DIR_T" APP_NAME="Watchtower" CLI_LINK="$CLI_LINK_T" bash -c '
        set -euo pipefail
        info() { echo "$1"; }
        ok() { echo "$1"; }
        warn() { echo "$1"; }
        sudo() { "$@"; }
        . "$0"' "$WORK_DIR/cli-link.sh" 2>&1
) || note_fail "install.sh cli-link ran: $OUT"
check_eq "install.sh links the helper's executable" "$(readlink "$CLI_LINK_T" 2>/dev/null || true)" \
    "$INSTALL_DIR_T/Watchtower.app/$HELPER_REL/Contents/MacOS/watchtower"
check_eq "the installed link runs the CLI" "$(cat "$CLI_LINK_T" 2>/dev/null || true)" "go cli"
OLD_LINK="$WORK_DIR/old-link"
ln -s "$INSTALL_DIR_T/Watchtower.app/Contents/MacOS/watchtower" "$OLD_LINK"
check_eq "an old link to Contents/MacOS/watchtower still reaches the CLI" "$(cat "$OLD_LINK" 2>/dev/null || true)" "go cli"

echo ""
if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES test(s) FAILED"
    exit 1
fi
echo "All CLI helper tests passed."
