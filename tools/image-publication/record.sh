#!/usr/bin/env bash
# Records which commit a controller image was built from, next to its digest,
# and checks that the image and the Terraform modules come from the same commit.
# It names no registry and holds no credentials; the record stays with the
# deployment's change request, not in this repository.
set -Eeuo pipefail

usage() {
  cat >&2 <<'USAGE'
usage:
  record.sh create (--digest sha256:<64 hex> | --metadata <buildx metadata file>)
                   --platform linux/<arch> --out <file> [--commit <40 hex>]
  record.sh check  --record <file> --modules-commit <40 hex>

create: without --commit, uses HEAD and requires a clean working tree.
check:  fails unless the record's commit equals the commit the Terraform
        modules are pinned to, and the record is well formed.
USAGE
  exit 2
}

fail() { printf 'error: %s\n' "$*" >&2; exit 1; }

is_commit() { [[ $1 =~ ^[0-9a-f]{40}$ ]]; }
is_digest() { [[ $1 =~ ^sha256:[0-9a-f]{64}$ ]]; }
is_platform() { [[ $1 =~ ^linux/(amd64|arm64)$ ]]; }

command -v ruby >/dev/null 2>&1 || fail "ruby is required to read and write JSON"

mode=${1:-}
[[ -n $mode ]] || usage
shift

digest="" metadata="" platform="" out="" commit="" record="" modules_commit=""
while [[ $# -gt 0 ]]; do
  [[ $# -ge 2 ]] || usage
  case $1 in
    --digest) digest=$2 ;;
    --metadata) metadata=$2 ;;
    --platform) platform=$2 ;;
    --out) out=$2 ;;
    --commit) commit=$2 ;;
    --record) record=$2 ;;
    --modules-commit) modules_commit=$2 ;;
    *) usage ;;
  esac
  shift 2
done

case $mode in
  create)
    [[ -n $out && -n $platform ]] || usage
    [[ -n $digest || -n $metadata ]] || fail "give --digest or --metadata"
    [[ -z $digest || -z $metadata ]] || fail "give --digest or --metadata, not both"
    if [[ -n $metadata ]]; then
      [[ -f $metadata ]] || fail "metadata file not found"
      digest=$(ruby -rjson -e 'print JSON.parse(File.read(ARGV[0]))["containerimage.digest"].to_s' "$metadata") || fail "metadata is not valid JSON"
    fi
    is_digest "$digest" || fail "image digest must be sha256:<64 lowercase hex> (a tag is not a digest)"
    is_platform "$platform" || fail "platform must be linux/amd64 or linux/arm64"
    if [[ -z $commit ]]; then
      [[ -z $(git status --porcelain) ]] || fail "working tree is not clean; commit or stash, or pass --commit for an already published commit"
      commit=$(git rev-parse HEAD)
    fi
    is_commit "$commit" || fail "commit must be the full 40-character lowercase SHA"
    [[ ! -e $out ]] || fail "$out already exists; records are not overwritten"
    recorded_at=${LEO_RECORD_NOW:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
    ruby -rjson -e '
      record = {
        "apiVersion" => "image-record.leorunners.io/v1",
        "kind" => "ControllerImageRecord",
        "commit" => ARGV[0],
        "image_digest" => ARGV[1],
        "platform" => ARGV[2],
        "recorded_at" => ARGV[3]
      }
      File.write(ARGV[4], JSON.pretty_generate(record) + "\n")
    ' "$commit" "$digest" "$platform" "$recorded_at" "$out"
    printf 'recorded image %s for commit %s in %s\n' "$digest" "$commit" "$out"
    ;;
  check)
    [[ -n $record && -n $modules_commit ]] || usage
    [[ -f $record ]] || fail "record not found: $record"
    is_commit "$modules_commit" || fail "module commit must be the full 40-character lowercase SHA"
    values=$(ruby -rjson -e 'r = JSON.parse(File.read(ARGV[0])); puts r["commit"].to_s, r["image_digest"].to_s' "$record") || fail "record is not valid JSON"
    record_commit=$(printf '%s\n' "$values" | sed -n 1p)
    record_digest=$(printf '%s\n' "$values" | sed -n 2p)
    is_commit "$record_commit" || fail "record has no valid commit"
    is_digest "$record_digest" || fail "record has no valid image digest"
    [[ $record_commit == "$modules_commit" ]] || fail "image was built from $record_commit but the modules are pinned to $modules_commit; image and modules must come from the same commit"
    printf 'ok: image %s and the modules both come from %s\n' "$record_digest" "$record_commit"
    ;;
  *) usage ;;
esac
