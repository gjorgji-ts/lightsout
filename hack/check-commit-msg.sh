#!/bin/bash
# Check that commit subjects follow Conventional Commits.
# With file arguments (the commit-msg hook), check the first line of each file.
# With no arguments (CI), check each line of stdin as one subject.
set -euo pipefail

pattern='^((feat|fix|chore|ci|docs|refactor|test|perf|build|style|revert)(\([[:alnum:]_./-]+\))?!?: .+|Merge |Revert "|fixup! |squash! )'
status=0

check() {
  if ! grep -qE "$pattern" <<< "$1"; then
    echo "Not a Conventional Commits subject: $1" >&2
    status=1
  fi
}

if [ $# -gt 0 ]; then
  for file in "$@"; do
    check "$(head -n 1 "$file")"
  done
else
  while IFS= read -r subject; do
    check "$subject"
  done
fi

exit "$status"
