#!/usr/bin/env bash
# Prints the git revision CI should diff against as "rev=<revision>", for use
# with $GITHUB_OUTPUT.
#
# Pull requests compare against their target branch. Pushes compare against the
# branch tip before the push (github.event.before), so a push carrying several
# commits is checked as a whole rather than only its last commit. Missing,
# all-zero (new branch), malformed or unreachable (force-pushed) values fall
# back to HEAD^.
#
# Inputs (environment): EVENT_NAME, PR_BASE_REF, PUSH_BEFORE.
set -euo pipefail

event="${EVENT_NAME:-}"
base_ref="${PR_BASE_REF:-}"
before="${PUSH_BEFORE:-}"

if [[ "$event" == "pull_request" ]]; then
  if [[ -n "$base_ref" ]] && git check-ref-format --branch "$base_ref" >/dev/null 2>&1; then
    echo "rev=origin/$base_ref"
    exit 0
  fi
  echo "rev=HEAD^"
  exit 0
fi

if [[ "$before" =~ ^[0-9a-f]{40}$|^[0-9a-f]{64}$ ]] &&
  [[ ! "$before" =~ ^0+$ ]] &&
  git cat-file -e "$before^{commit}" 2>/dev/null; then
  echo "rev=$before"
  exit 0
fi
echo "rev=HEAD^"
