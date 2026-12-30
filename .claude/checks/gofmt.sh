#!/usr/bin/env bash
# List the files gofmt would reformat, and fail when there are any. Changes nothing.
#
# Synced by `dx chat sync` from dx/chat-templates/checks/; change the template, not this file.
#
# Usage: bash .claude/checks/gofmt.sh [path...]   the whole module when no path is given

set -euo pipefail

[[ $# -gt 0 ]] || set -- .
# `--` keeps every argument a path, so none can be a flag that writes.
unformatted=$(gofmt -s -l -- "$@")
if [[ -n "$unformatted" ]]; then
    printf 'gofmt found unformatted files:\n%s\n' "$unformatted" >&2
    exit 1
fi
