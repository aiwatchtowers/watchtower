#!/bin/bash
# Tests for .claude/skills/module-review/run.py (work list, status, validation,
# coverage). The cases live in module_review_test.py; each builds its own
# temporary git repository and map, so neither the private module map nor the
# network is needed. Needs python3, git and go.
set -euo pipefail

cd "$(dirname "$0")"
exec python3 -B -m unittest module_review_test
