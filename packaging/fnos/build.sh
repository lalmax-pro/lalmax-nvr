#!/usr/bin/env bash
# Build native fnOS packages from the current checkout. Signing material stays
# outside the staging directory. No fnpack certificate import is required.
set -euo pipefail
export COPYFILE_DISABLE=1
here=$(cd "$(dirname "$0")" && pwd)
cd "$here/../.."
out="$PWD/dist/fnos"
fnpack=$(command -v "${FNPACK:-fnpack}") || { echo 'fnpack is required' >&2; exit 1; }
[[ "$fnpack" = /* ]] || fnpack="$PWD/$fnpack"
version=${VERSION:-$(awk '$1 == "version" {print $3}' "$here/manifest")}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+)?$ ]] || { echo 'Expected X.Y.Z or X.Y.Z-N' >&2; exit 1; }
sign=()
suffix=
if [[ "${1:-}" == --nosign ]]; then
    sign=(--nosign)
    suffix=-unsigned
    shift
else
    for tool in python3 openssl; do
        command -v "$tool" >/dev/null || { echo "$tool is required to verify signed FPKs" >&2; exit 1; }
    done
    if [[ -n "${FN_CERT_DIR:-}" ]]; then
        certdir=$(cd "$FN_CERT_DIR" && pwd)
        cert="$certdir/developer.crt"
        sign=(--key "$certdir/developer.key" --cert "$cert")
    else
        # Use the local fnpack store as the trust anchor, never the package itself.
        cert=$("$fnpack" cert status | sed -n 's/^[[:space:]]*Cert:[[:space:]]*//p')
    fi
    if [[ ! -f "$cert" || ! -r "$cert" ]]; then
        echo 'Cannot read developer.crt. Set FN_CERT_DIR or import a certificate with fnpack.' >&2
        exit 1
    fi
fi
(( $# )) || set -- amd64 arm64
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stage="$work/lalmax-nvr"
mkdir -p "$stage"/{app/bin,app/ui/images,app/licenses,config,cmd,wizard}
# Explicit allowlist so workspace configuration, keys and data cannot be bundled.
cp "$here"/config/{privilege,resource} "$stage/config/"
cp "$here/app/ui/config" "$stage/app/ui/"
cp "$here/wizard/install" "$stage/wizard/"
cp "$here"/cmd/{main,install_callback} "$stage/cmd/"
for hook in install_init upgrade_init upgrade_callback uninstall_init uninstall_callback config_init config_callback; do
    printf '#!/bin/bash\nexit 0\n' >"$stage/cmd/$hook"
done
chmod 755 "$stage"/cmd/*
cp LICENSE "$stage/app/licenses/lalmax-nvr.txt"
for module in third/lal third/lalmax internal/g726/predictor internal/voip internal/xiaomi/tutk; do
    cp "$module/LICENSE" "$stage/app/licenses/${module##*/}.txt"
done
for size in 64 256; do
    icon="$stage/app/ui/images/icon_$size.png"
    if command -v sips >/dev/null; then
        sips -z "$size" "$size" web/public/lalmax-nvr-logo.png --out "$icon" >/dev/null
    else
        convert web/public/lalmax-nvr-logo.png -resize "${size}x${size}" "$icon"
    fi
done
cp "$stage/app/ui/images/icon_64.png" "$stage/ICON.PNG"
cp "$stage/app/ui/images/icon_256.png" "$stage/ICON_256.PNG"

[[ -d web/node_modules ]] || npm --prefix web ci
npm --prefix web run build
test -s web/dist/index.html
test -d web/dist/assets
# Mirror Vite output, dropping obsolete hashed assets before Go embeds them.
rsync -a --delete web/dist/assets/ internal/ui/static/assets/
rsync -a --exclude=/assets/ web/dist/ internal/ui/static/

for arch in "$@"; do
    case "$arch" in
        amd64) platform=x86 ;;
        arm64) platform=arm ;;
        *) echo 'Expected amd64 or arm64' >&2; exit 1 ;;
    esac
    sed -e "s/^platform = .*/platform = $platform/" -e "s/^version = .*/version = $version/" \
        "$here/manifest" > "$stage/manifest"
    tool=$(bash "$here/snapshot-tool.sh" "$arch")
    cp "$tool/nvr-ffmpeg" "$stage/app/bin/"
    cp "$tool/ffmpeg-LGPL-2.1.txt" "$here/snapshot-tool.sh" "$stage/app/licenses/"
    cp "$tool/../../ffmpeg-8.1.4.tar.xz" "$stage/app/licenses/"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false \
        -ldflags "-s -w -X main.appVersion=$version" \
        -o "$stage/app/bin/lalmax-nvr" ./cmd/lalmax-nvr
    (cd "$stage" && "$fnpack" build ${sign[@]+"${sign[@]}"})
    file="lalmax-nvr-$version-$platform$suffix.fpk"
    mv "$stage/lalmax-nvr.fpk" "$work/$file"
    if [[ -z "$suffix" ]]; then
        python3 "$here/verify_fpk.py" "$cert" "$work/$file"
    fi
    mv "$work/$file" "$out/$file"
    (cd "$out" && shasum -a 256 "$file" | tee "$file.sha256")
done
