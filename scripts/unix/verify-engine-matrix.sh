#!/usr/bin/env bash
# Run from the candidate checkout; never modify the supplied legacy worktree.
set -euo pipefail
if [[ $# != 1 ]]; then echo "usage: $0 <legacy-checkout>" >&2; exit 2; fi
legacy="$(cd "$1" && pwd -P)"
cd "$(dirname "$0")/../.."
out="$(mktemp -d)"
echo "Evidence: $out"
for tool in go ffmpeg ffprobe; do command -v "$tool" >/dev/null; done
for profile in v4 legacy; do
  engine="$PWD"
  if [[ "$profile" == legacy ]]; then engine="$legacy"; fi
  git -C "$engine" diff --quiet HEAD -- third/lal third/lalmax go.mod go.sum || {
    echo "Engine changes outside recorded revision: $engine" >&2; exit 1;
  }
  git -C "$engine" rev-parse HEAD:third/lal HEAD:third/lalmax >"$out/$profile.trees"
  if [[ "$profile" == legacy ]] && cmp -s "$out/v4.trees" "$out/legacy.trees"; then
    echo "Expected two distinct engine revisions" >&2; exit 1
  fi
  for suite in matrix relay; do
    log="$out/$profile-$suite.log"
    V4_ENGINE_ROOT="$engine" V4_ENGINE_CLASS="$profile" python3 -u scripts/unix/soak-recording-v4.py "--$suite" 2>&1 | tee "$log"
    if grep -q -- '--- SKIP:' "$log"; then echo "Incomplete: $log" >&2; exit 1; fi
    if [[ "$suite" == matrix ]]; then
      test "$(grep -c -- '--- PASS: TestEngineMatrix/.*/pull/' "$log")" = 18
    else
      test "$(grep -c -- '--- PASS: TestLalmaxG726Relay/' "$log")" = 16
      test "$(grep -c -- '--- PASS: TestEngineRTSPAudio/' "$log")" = 6
    fi
  done
done
echo "80 checks: 78 recordings and 2 expected legacy fMP4 rejections."
