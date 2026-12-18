#!/usr/bin/env bash
# Fixture controls for every custom check in .kube-linter.yaml: a positive
# control that must fire and a negative control that must stay silent, run
# through the pinned kube-linter (adapted from the rhai-kube-linter skill's
# tests/custom-checks.sh).
#
# Usage (from any directory):
#   bash test/kube-linter/custom-checks.sh [config]
#
# A control asserts more than the finding count. A positive control that
# stays silent is a control failure, not evidence the check does not fire:
# it must exit 1 with the expected check name and count, and no finding
# from any other check. A negative control must exit 0 with no findings at
# all. "no valid objects found"
# voids a control outright: an unquoted YAML 1.1 boolean-like scalar
# (y/n/yes/no/on/off) in a fixture decodes as a boolean and silently drops
# the object, so the scalar scan below rejects that fixture class. A CEL
# evaluation error is reported under the check name in v0.8.3 plain output;
# it is rejected here so a broken expression cannot pass a positive control.
#
# Requires go; downloads the pinned kube-linter on first use.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
fixtures="$root/test/kube-linter/fixtures"
config="${1:-$root/.kube-linter.yaml}"
version="v0.8.3"

[ -f "$config" ] || { printf 'config not found: %s\n' "$config" >&2; exit 2; }

out='' status=0
run() { # fixture: lint it; combined output in $out, exit status in $status
  out="$(env GOFLAGS= GOWORK=off GOTOOLCHAIN=auto go run "golang.stackrox.io/kube-linter/cmd/kube-linter@$version" lint \
    --config "$config" --format plain "$1" 2>&1)" && status=0 || status=$?
}

failures=0
boolean_like_scalars='(y|Y|n|N|yes|Yes|YES|no|No|NO|on|On|ON|off|Off|OFF)'
assert() { # label check expected-count fixture
  local label="$1" check="$2" expected="$3" fixture="$fixtures/$4" count
  if grep -Eq ":[[:space:]]*${boolean_like_scalars}([[:space:]]+#.*)?\$" "$fixture"; then
    printf 'FAIL %s: fixture has an unquoted YAML 1.1 boolean-like scalar (y/n/yes/no/on/off); the control is void\n' "$label" >&2
    failures=$((failures + 1))
    return
  fi
  run "$fixture"
  if grep -qF 'no valid objects found' <<<"$out"; then
    printf 'FAIL %s: no valid objects found; the fixture decoded to nothing, the control is void\n' "$label" >&2
    failures=$((failures + 1))
    return
  fi
  if grep -qF 'error evaluating CEL check expression:' <<<"$out"; then
    printf 'FAIL %s: CEL evaluation error (not a finding)\n' "$label" >&2
    failures=$((failures + 1))
    return
  fi
  # Plain output reports each finding as "(check: <name>, remediation: ...)";
  # the trailing comma keeps one check name from matching another as a prefix.
  count="$(grep -cF "(check: ${check}," <<<"$out" || true)"
  total="$(grep -cF '(check: ' <<<"$out" || true)"
  if [ "$status" -gt 1 ]; then
    printf 'FAIL %s: kube-linter exited %s (operational failure)\n' "$label" "$status" >&2
    failures=$((failures + 1))
  elif [ "$expected" -gt 0 ]; then
    if [ "$status" -ne 1 ]; then
      printf 'FAIL %s: positive control exited %s, expected 1; silence is a control failure, not evidence\n' "$label" "$status" >&2
      failures=$((failures + 1))
    elif [ "$total" -ne "$count" ]; then
      # A positive control proves one check: any other finding means the
      # fixture exercises more than it claims, so its count is not evidence.
      printf 'FAIL %s: %s finding(s) from checks other than %s\n' "$label" "$((total - count))" "$check" >&2
      printf '%s\n' "$out" >&2
      failures=$((failures + 1))
    elif [ "$count" -eq "$expected" ]; then
      printf 'PASS %s: %s finding(s) for %s\n' "$label" "$count" "$check"
    else
      printf 'FAIL %s: %s finding(s) for %s, expected %s\n' "$label" "$count" "$check" "$expected" >&2
      failures=$((failures + 1))
    fi
  elif [ "$status" -eq 0 ] && [ "$count" -eq 0 ]; then
    printf 'PASS %s: silent\n' "$label"
  else
    printf 'FAIL %s: negative control exited %s with %s finding(s) for %s\n' "$label" "$status" "$count" "$check" >&2
    printf '%s\n' "$out" >&2
    failures=$((failures + 1))
  fi
}

assert 'no-system-group-binding: system:authenticated group fires' \
  no-system-group-binding 1 no-system-group-binding-positive.yaml
assert 'no-system-group-binding: non-system group and SA stay silent' \
  no-system-group-binding 0 no-system-group-binding-negative.yaml
assert 'sa-subject-namespace: namespace-less CRB subject fires' \
  sa-subject-namespace 1 sa-subject-namespace-positive.yaml
assert 'sa-subject-namespace: namespaced CRB subject and RoleBinding default stay silent' \
  sa-subject-namespace 0 sa-subject-namespace-negative.yaml
assert 'sa-subject-exists: cross-namespace RoleBinding subject fires' \
  sa-subject-exists 1 sa-subject-exists-positive.yaml
assert 'sa-subject-exists: CRB subject in the wrong namespace fires' \
  sa-subject-exists 1 sa-subject-exists-clusterrolebinding-positive.yaml
assert 'sa-subject-exists: same-namespace and explicit-namespace subjects stay silent' \
  sa-subject-exists 0 sa-subject-exists-negative.yaml
assert 'sa-subject-exists: corpus without ServiceAccounts is skipped (coverage limit)' \
  sa-subject-exists 0 sa-subject-exists-no-serviceaccounts-negative.yaml

# 0 or 1: a raw failure count would wrap modulo 256 as an exit status.
exit $((failures > 0 ? 1 : 0))
