#!/usr/bin/env bash
set -euo pipefail

if (( $# == 0 )); then
  echo "Usage: $0 <pkg1> <pkg2> ..." >&2
  exit 2
fi

cd "$(dirname "$0")/.."
export LC_ALL=C

ci_packages=$(go list "$@" | sort -u)
repo_packages=$(go list ./... | sort -u)
missing=$(comm -23 <(printf '%s\n' "$repo_packages") <(printf '%s\n' "$ci_packages"))

if [[ -n "$missing" ]]; then
  echo 'Packages missing from the CI matrix:' >&2
  printf '%s\n' "$missing" | sed 's/^/- /' >&2
  exit 1
fi

echo 'The CI matrix covers all repository packages.'
