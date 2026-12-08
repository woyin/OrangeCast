#!/usr/bin/env bash
set -euo pipefail

if (( $# < 3 )) || [[ ! "$1" =~ ^[1-9][0-9]*$ || ! "$2" =~ ^[1-9][0-9]*$ || -z "$3" || "$3" == -* ]]; then
  echo "Usage: $0 <shard_index_1_based> <shard_total> <pkg> [extra go test flags...]" >&2
  exit 2
fi

shard_index=$1
shard_total=$2
pkg=$3
shift 3

if [[ "$(( shard_index ))" != "$shard_index" || "$(( shard_total ))" != "$shard_total" ]] || (( shard_index > shard_total )); then
  echo "Invalid shard: require 1 <= shard_index <= shard_total within Bash's integer range." >&2
  exit 2
fi

cd "$(dirname "$0")/.."

tests=$(go test -list '^Test' "$pkg")
pattern=''
test_index=0
while IFS= read -r test_name; do
  [[ "$test_name" == Test* ]] || continue
  if (( test_index % shard_total == shard_index - 1 )); then
    pattern="${pattern}${pattern:+|}${test_name}"
  fi
  test_index=$(( test_index + 1 ))
done <<< "$tests"

if [[ -z "$pattern" ]]; then
  echo "Shard $shard_index/$shard_total has no tests in $pkg."
  exit 0
fi

go test "$@" -run "^(${pattern})$" "$pkg"
