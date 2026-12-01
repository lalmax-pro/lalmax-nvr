#!/usr/bin/env bash
set -euo pipefail

if (( $# < 1 || $# > 2 )); then
  printf 'Usage: %s RELEASE_JSON [WORKFLOW_ARTIFACTS_DIR]\n' "$0" >&2
  exit 2
fi

archive_paths='[
  "lalmax-nvr-home-assistant/lalmax_nvr.zip",
  "lalmax-nvr-linux-amd64/lalmax-nvr-linux-amd64.tar.gz",
  "lalmax-nvr-linux-arm64/lalmax-nvr-linux-arm64.tar.gz",
  "lalmax-nvr-linux-armv7/lalmax-nvr-linux-armv7.tar.gz",
  "lalmax-nvr-windows-amd64/lalmax-nvr-windows-amd64.zip",
  "lalmax-nvr-darwin-amd64/lalmax-nvr-darwin-amd64.tar.gz",
  "lalmax-nvr-darwin-arm64/lalmax-nvr-darwin-arm64.tar.gz"
]'

verified=$(jq -ces --argjson archive_paths "$archive_paths" '
  (if length == 1 and (.[0] | type) == "object" then .[0].assets
   else error("expected one GitHub release object") end) as $assets
  | if ($assets | type) != "array" then error("expected a release assets array") else $archive_paths end
  | map(
      . as $path | (split("/") | last) as $name
      | [$assets[] | objects | select(.name == $name)]
      | if length != 1 then error("expected exactly one release archive \($name), found \(length)") else .[0] end
      | if .state != "uploaded" then error("release archive \($name) is not uploaded")
        elif (.size | type) != "number" or (.size | isfinite | not) or .size <= 0 or (.size | floor) != .size
          then error("release archive \($name) must have a positive integer size")
        elif (.digest | type) != "string" or (.digest | test("\\Asha256:[0-9a-f]{64}\\z") | not)
          then error("release archive \($name) must have a lowercase SHA-256 digest")
        else {name: $name, size: (.size | floor), digest, path: $path} end
    )
  | sort_by(.name)
' < "$1")

if (( $# == 2 )); then
  records=$(jq -r '.[] | [.path, .size, .digest] | @tsv' <<< "$verified")
  while IFS=$'\t' read -r path size digest; do
    archive="$2/$path"
    if [[ ! -f "$archive" ]]; then
      printf 'Missing built release archive: %s\n' "$archive" >&2
      exit 1
    fi
    actual_size=$(wc -c < "$archive")
    if [[ "${actual_size//[[:space:]]/}" != "$size" ]]; then
      printf 'Built release archive size differs from the published size: %s\n' "$archive" >&2
      exit 1
    fi
    actual_hash=$(sha256sum < "$archive")
    if [[ "sha256:${actual_hash%% *}" != "$digest" ]]; then
      printf 'Built release archive SHA-256 differs from the published digest: %s\n' "$archive" >&2
      exit 1
    fi
  done <<< "$records"
fi

jq -c 'map({name, size, digest})' <<< "$verified"
