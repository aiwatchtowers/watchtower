#!/bin/bash
# Manual check of the Files pane's editor page: drives
# WatchtowerDesktop/Sources/CodeEditorWeb/index.html in a headless WKWebView
# the way the Desktop's MonacoEditorView does (show / reload replace|force|
# rebase / rename / close / takePending, edit revisions, reveal, go to
# definition, usages and the cursor stream, Monaco's keybindings for the app's
# navigation chords, the code question messages — selection, scroll, askAI,
# selectionRect, proposeEdit/clearProposal, applyEdit, setReadOnly, the editable posts dictation reads) and spot-checks the file associations and Monarch
# grammars of languages.js and the TextMate highlighting of textmate.js, and smoke-tests the Changes pane's diff page
# (diff.html: showDiff, setComments, the Comment and Ask agent posts, folding and setFullFile, go to definition and usages on the new side — the shared codenav.js both pages load). CI runs it in the Swift Test job; run it locally after touching
# CodeEditorWeb/ or bumping Monaco.
#
# Needs the Monaco build and the TextMate grammars: scripts/fetch-monaco.sh. Loads local files only.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
WEB="$(dirname "$SCRIPT_DIR")/WatchtowerDesktop/Sources/CodeEditorWeb"

if [ ! -f "$WEB/vs/loader.js" ]; then
    echo "Monaco is not installed in WatchtowerDesktop/Sources/CodeEditorWeb/vs." >&2
    echo "Run scripts/fetch-monaco.sh first." >&2
    exit 2
fi

if [ ! -f "$WEB/textmate/vscode-textmate.js" ]; then
    echo "The TextMate grammars are not installed in WatchtowerDesktop/Sources/CodeEditorWeb/textmate." >&2
    echo "Run scripts/fetch-monaco.sh first." >&2
    exit 2
fi

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "==> Compiling the harness..."
xcrun swiftc -swift-version 5 -o "$TMP/editor-bridge-check" "$SCRIPT_DIR/editor-bridge-check.swift"

echo "==> Running against CodeEditorWeb/index.html"
"$TMP/editor-bridge-check" "$WEB"
