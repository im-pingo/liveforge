#!/usr/bin/env bash
# Tests for tools/ci-baseline.sh against a throwaway repository.
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ci-baseline.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

git -C "$work" init -q
git -C "$work" -c user.name=ci -c user.email=ci@example.invalid commit -q --allow-empty -m first
first="$(git -C "$work" rev-parse HEAD)"
git -C "$work" -c user.name=ci -c user.email=ci@example.invalid commit -q --allow-empty -m second
git -C "$work" -c user.name=ci -c user.email=ci@example.invalid commit -q --allow-empty -m third

failures=0
expect() {
  local name="$1" want="$2"
  shift 2
  local got
  got="$(cd "$work" && env -i PATH="$PATH" "$@" "$script")"
  if [[ "$got" != "$want" ]]; then
    echo "FAIL $name: got '$got', want '$want'" >&2
    failures=$((failures + 1))
  fi
}

zero=0000000000000000000000000000000000000000

expect "pull request uses the target branch" "rev=origin/main" \
  EVENT_NAME=pull_request PR_BASE_REF=main PUSH_BEFORE=
expect "push covers every pushed commit" "rev=$first" \
  EVENT_NAME=push PUSH_BEFORE="$first"
expect "new branch push falls back to the parent" "rev=HEAD^" \
  EVENT_NAME=push PUSH_BEFORE="$zero"
expect "missing push baseline falls back to the parent" "rev=HEAD^" \
  EVENT_NAME=push PUSH_BEFORE=
expect "unknown force-pushed baseline falls back to the parent" "rev=HEAD^" \
  EVENT_NAME=push PUSH_BEFORE=1111111111111111111111111111111111111111
expect "malformed baseline is rejected" "rev=HEAD^" \
  EVENT_NAME=push PUSH_BEFORE="$first
injected=1"
expect "malformed pull request base is rejected" "rev=HEAD^" \
  EVENT_NAME=pull_request PR_BASE_REF="main
injected=1"

if ((failures > 0)); then
  echo "ci-baseline: $failures failure(s)" >&2
  exit 1
fi
echo "ci-baseline tests passed"
