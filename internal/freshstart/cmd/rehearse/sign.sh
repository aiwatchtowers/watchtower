#!/bin/bash
# Signs the built rehearsal tool, for the owner (README.md):
#
#   sign.sh <reviewed commit> <provisioning profile> [signing identity]
#
# It takes a private copy of ~/watchtower-rehearsal/built, checks that it is
# exactly what was built from that commit, signs the copy, and only then puts
# it in ~/watchtower-rehearsal/tool in place of an older one. README.md has the
# line that compares this script with the commit before it runs.
set -euo pipefail

die() {
	echo "NOT SIGNED: $1" >&2
	exit 1
}

{ [ $# -ge 2 ] && [ $# -le 3 ]; } || die "usage: sign.sh <reviewed commit> <provisioning profile> [signing identity]"
commit=$1
profile=$2
identity=${3:-Developer ID Application}
[[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the commit is its whole 40-digit hash"
[ -f "$profile" ] || die "there is no provisioning profile at that path"
[ -n "${HOME:-}" ] || die "HOME is not set"

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P) || die "the script's folder cannot be read"
src=internal/freshstart/cmd/rehearse
name="Watchtower Rehearse.app"
root="$HOME/watchtower-rehearsal"
[ -d "$root/built/$name" ] || die "the tool is not built"

# mktemp makes it 0700; beside its last place, so the move at the end is one.
work=$(mktemp -d "$root/.signing.XXXXXX") || die "no private folder"
trap 'rm -rf "$work"' EXIT
app="$work/$name"
cp -RP "$root/built/$name" "$app"

# Exactly these files, and nothing that is neither a file nor a folder.
expected="./Contents/Info.plist
./Contents/MacOS/watchtower-rehearse
./Contents/Resources/rehearse.sb
./Contents/Resources/run.sh"
files=$(cd "$app" && find . -type f | LC_ALL=C sort) || die "the bundle cannot be listed"
others=$(cd "$app" && find . ! -type f ! -type d) || die "the bundle cannot be listed"
[ "$files" = "$expected" ] || die "the bundle does not hold exactly the expected files"
{ [ -z "$others" ] && [ ! -L "$app" ]; } || die "the bundle has a link in it"

# same <path in the commit> <file>
same() {
	git -C "$here" show "$commit:$1" >"$work/reviewed" 2>/dev/null || die "the commit has no $1"
	cmp -s "$work/reviewed" "$2" || die "$1 is not as in the commit"
}
same "$src/Info.plist" "$app/Contents/Info.plist"
same "$src/run.sh" "$app/Contents/Resources/run.sh"
same "$src/rehearse.sb" "$app/Contents/Resources/rehearse.sb"

go version -m "$app/Contents/MacOS/watchtower-rehearse" >"$work/build" || die "the binary does not say how it was built"
stamped() { grep -qxF -- "$1" "$work/build"; }
stamped $'\tpath\twatchtower/internal/freshstart/cmd/rehearse' || die "the binary is another program"
stamped $'\tbuild\tvcs.revision='"$commit" || die "the binary was built from another commit, or does not say from which"
stamped $'\tbuild\tvcs.modified=false' || die "the binary was built from a changed checkout"
# With the tag osusergo the account's home would come from $HOME.
if grep -qF $'\tbuild\t-tags=' "$work/build"; then die "the binary was built with build tags"; fi

# From here on as scripts/build-app.sh signs the CLI helper (SIGNED_CLI_ENTITLEMENTS,
# app-codesign), with an identifier of its own.
buddy=/usr/libexec/PlistBuddy
security cms -D -i "$profile" >"$work/profile.plist" || die "the provisioning profile cannot be read"
app_id=$("$buddy" -c 'Print :Entitlements:com.apple.application-identifier' "$work/profile.plist") || die "the profile has no application id"
team_id=$("$buddy" -c 'Print :Entitlements:com.apple.developer.team-identifier' "$work/profile.plist") || die "the profile has no team id"
[[ $team_id =~ ^[A-Z0-9]+$ ]] || die "the profile has no usable team id"
[ "$app_id" = "$team_id.com.watchtower.desktop" ] || die "the profile is not the app's (<TEAM>.com.watchtower.desktop)"
git -C "$here" show "$commit:scripts/WatchtowerCLI.entitlements" >"$work/entitlements" || die "the commit has no entitlements"
"$buddy" -c "Add :com.apple.application-identifier string $app_id" "$work/entitlements"
"$buddy" -c "Add :com.apple.developer.team-identifier string $team_id" "$work/entitlements"
"$buddy" -c "Delete :keychain-access-groups" "$work/entitlements"
"$buddy" -c "Add :keychain-access-groups array" "$work/entitlements"
"$buddy" -c "Add :keychain-access-groups:0 string $app_id" "$work/entitlements"

cp "$profile" "$app/Contents/embedded.provisionprofile"
codesign --force --options runtime --timestamp=none --identifier watchtower-rehearse \
	--entitlements "$work/entitlements" --sign "$identity" "$app"
# The requirement README.md's run line asks for.
codesign --verify --strict -R "=identifier \"watchtower-rehearse\" and anchor apple generic and certificate leaf[subject.OU] = \"$team_id\"" "$app"

mkdir -p "$root/tool"
if [ -e "$root/tool/$name" ]; then mv "$root/tool/$name" "$work/old"; fi
mv "$app" "$root/tool/$name"
echo "SIGNED: $commit"
echo "The team for the run line: $team_id"
