#!/usr/bin/env bash
# The queue's tests, with the race detector. They wait a lot, and take minutes.
# DLISH_PART=2/3 runs the second third, so that machines can share them.
set -euo pipefail
package=./internal/queue
part=${DLISH_PART:-1/1}
[[ $part =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || { echo "DLISH_PART must look like 2/3, not $part" >&2; exit 1; }
number=${BASH_REMATCH[1]} of=${BASH_REMATCH[2]}
((number <= of)) || { echo "there is no part $part" >&2; exit 1; }
# Without -run, a part of one also runs whatever -list may not name.
((of > 1)) || exec go test -race -timeout 20m "$package"

names=$(go test -race -list . "$package" | grep -E '^(Test|Example|Fuzz)')
mine=$(awk -v n="$number" -v of="$of" 'NR % of == n - 1' <<<"$names" | paste -sd '|' -)
echo "part $part: $(tr '|' '\n' <<<"$mine" | wc -l | tr -d ' ') of $(wc -l <<<"$names" | tr -d ' ') tests"
exec go test -race -timeout 20m -run "^($mine)\$" "$package"
