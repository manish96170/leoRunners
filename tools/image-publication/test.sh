#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
script="$root/record.sh"
bash -n "$script"

tmp=$(mktemp -d "${TMPDIR:-/tmp}/leo-image-publication-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

commit=0123456789abcdef0123456789abcdef01234567
other=fedcba9876543210fedcba9876543210fedcba98
digest=sha256:$(printf 'a%.0s' $(seq 1 64))

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
expect_fail() {
  local label=$1
  shift
  if "$@" >"$tmp/out" 2>"$tmp/err"; then fail "$label: expected failure"; fi
}

# create writes a record binding the digest to the commit
LEO_RECORD_NOW=2026-12-01T10:00:00Z "$script" create --digest "$digest" --commit "$commit" --platform linux/amd64 --out "$tmp/record.json"
grep -F "\"commit\": \"$commit\"" "$tmp/record.json" >/dev/null || fail "commit missing from record"
grep -F "\"image_digest\": \"$digest\"" "$tmp/record.json" >/dev/null || fail "digest missing from record"
grep -F '"recorded_at": "2026-12-01T10:00:00Z"' "$tmp/record.json" >/dev/null || fail "time missing from record"
grep -F '"platform": "linux/amd64"' "$tmp/record.json" >/dev/null || fail "platform missing from record"

# the digest can come from buildx --metadata-file
printf '{"containerimage.digest":"%s","image.name":"example.invalid/x"}\n' "$digest" >"$tmp/meta.json"
"$script" create --metadata "$tmp/meta.json" --commit "$commit" --platform linux/amd64 --out "$tmp/record2.json"
grep -F "\"image_digest\": \"$digest\"" "$tmp/record2.json" >/dev/null || fail "digest from metadata missing"
# the registry and image name are not recorded
if grep -F 'example.invalid' "$tmp/record2.json" >/dev/null; then fail "registry name leaked into the record"; fi

# bad input is refused
expect_fail "short digest" "$script" create --digest sha256:abc --commit "$commit" --platform linux/amd64 --out "$tmp/x.json"
expect_fail "tag instead of digest" "$script" create --digest latest --commit "$commit" --platform linux/amd64 --out "$tmp/x.json"
expect_fail "short commit" "$script" create --digest "$digest" --commit abc123 --platform linux/amd64 --out "$tmp/x.json"
expect_fail "upper-case commit" "$script" create --digest "$digest" --commit "$(printf %s "$commit" | tr a-f A-F)" --platform linux/amd64 --out "$tmp/x.json"
expect_fail "bad platform" "$script" create --digest "$digest" --commit "$commit" --platform amd64 --out "$tmp/x.json"
expect_fail "missing digest" "$script" create --commit "$commit" --platform linux/amd64 --out "$tmp/x.json"
expect_fail "digest and metadata both" "$script" create --digest "$digest" --metadata "$tmp/meta.json" --commit "$commit" --platform linux/amd64 --out "$tmp/x.json"
printf '{}' >"$tmp/empty.json"
expect_fail "metadata without a digest" "$script" create --metadata "$tmp/empty.json" --commit "$commit" --platform linux/amd64 --out "$tmp/x.json"
expect_fail "overwrite" "$script" create --digest "$digest" --commit "$commit" --platform linux/amd64 --out "$tmp/record.json"

# check enforces the same-commit rule
"$script" check --record "$tmp/record.json" --modules-commit "$commit" >/dev/null || fail "matching commits refused"
expect_fail "different module commit" "$script" check --record "$tmp/record.json" --modules-commit "$other"
expect_fail "abbreviated module commit" "$script" check --record "$tmp/record.json" --modules-commit "${commit:0:7}"
printf '{"commit":"%s","image_digest":"sha256:short"}' "$commit" >"$tmp/bad-record.json"
expect_fail "record with a bad digest" "$script" check --record "$tmp/bad-record.json" --modules-commit "$commit"
expect_fail "missing record" "$script" check --record "$tmp/nope.json" --modules-commit "$commit"

# without --commit the working tree must be clean and at a real commit
repo="$tmp/repo"
mkdir "$repo"
git -C "$repo" init -q
git -C "$repo" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m init
(cd "$repo" && "$script" create --digest "$digest" --platform linux/amd64 --out "$tmp/head.json")
head_commit=$(git -C "$repo" rev-parse HEAD)
grep -F "\"commit\": \"$head_commit\"" "$tmp/head.json" >/dev/null || fail "HEAD commit not recorded"
echo dirty >"$repo/file"
expect_fail "dirty tree" bash -c "cd '$repo' && '$script' create --digest '$digest' --platform linux/amd64 --out '$tmp/dirty.json'"

# nothing credential-like in the script
if grep -nE 'AKIA[0-9A-Z]{16}|BEGIN .*PRIVATE KEY|gh[pousr]_[A-Za-z0-9_]+' "$script" >/dev/null; then fail "credential-like text in script"; fi

printf '%s\n' 'image publication record tests passed'
