#!/usr/bin/env bash
# Build a standalone, snapshot-only FFmpeg executable from unmodified LGPL source.
set -euo pipefail
case ${1:?expected amd64 or arm64} in
    amd64) cpu=x86_64 ;;
    arm64) cpu=aarch64 ;;
    *) exit 2 ;;
esac
version=8.1.4
sha=8155bdaf6640bfcec206d543a152832d1737a225eb64edf7d9e4f912f0f04bac
cache=${FN_TOOL_CACHE:-"$HOME/.cache/lalmax-nvr/fnos"}
mkdir -p "$cache"
cache=$(cd "$cache" && pwd)
archive="ffmpeg-$version.tar.xz"
key=$(shasum -a 256 "$0" | cut -d' ' -f1)
out="$cache/$key/$cpu"
if [[ -x "$out/nvr-ffmpeg" ]]; then
    echo "$out"
    exit 0
fi
work=$(mktemp -d "$cache/build.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
(
    cd "$work"
    if [[ ! -f "$cache/$archive" ]]; then
        curl -fLsS --retry 3 "https://ffmpeg.org/releases/$archive" -o "$archive"
        echo "$sha  $archive" | shasum -a 256 -c -
        mv "$archive" "$cache/"
    fi
    echo "$sha  $cache/$archive" | shasum -a 256 -c -
    tar xf "$cache/$archive"
    cd "ffmpeg-$version"
    # The x86 musl build produced striped JPEGs when scaling YUV420.
    # Keep the portable path on x86, where even broken images decoded.
    asm=--disable-x86asm
    if [[ "$cpu" == x86_64 ]]; then asm=--disable-asm; fi
    ./configure --target-os=linux --arch="$cpu" --enable-cross-compile \
        --cc="zig cc -target $cpu-linux-musl" --ar="zig ar" --ranlib="zig ranlib" \
        --extra-ldflags=-static --disable-stripping --disable-debug --disable-doc \
        "$asm" --disable-autodetect --disable-everything --disable-ffplay --disable-ffprobe \
        --enable-ffmpeg --enable-protocol=pipe,tcp,udp,rtp,http,rtmp \
        --enable-demuxer=h264,hevc,rtsp,rtp,sdp,flv,mjpeg --enable-parser=h264,hevc,mjpeg \
        --enable-decoder=h264,hevc,mjpeg --enable-encoder=mjpeg --enable-muxer=image2pipe \
        --enable-filter=scale,setsar,format
    make -j"${FN_JOBS:-6}" ffmpeg
    mkdir -p "$out"
    cp COPYING.LGPLv2.1 "$out/ffmpeg-LGPL-2.1.txt"
    cp ffmpeg "$work/nvr-ffmpeg"
    mv "$work/nvr-ffmpeg" "$out/"
) >&2
echo "$out"
