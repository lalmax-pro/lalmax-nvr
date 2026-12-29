#!/bin/bash
# Run as an unprivileged user in a disposable Linux container with no network.
set -euo pipefail
[[ $EUID != 0 && $(uname -s) == Linux ]] || exit 2
archive=$(realpath "${1:?expected path to a trusted .fpk}")
cd "$(mktemp -d)"
export TRIM_APPDEST="$PWD/target" TRIM_PKGETC="$PWD/etc" TRIM_PKGVAR="$PWD/var"
export TRIM_TEMP_LOGFILE="$PWD/error"
mkdir target etc var
tar -xzf "$archive"
tar -xzf app.tgz -C target
test -x target/bin/lalmax-nvr
test -x target/bin/nvr-ffmpeg
target/bin/nvr-ffmpeg -version >/dev/null
target/bin/lalmax-nvr -version

status_stopped() {
    local rc=0
    cmd/main status || rc=$?
    [[ "$rc" == 3 ]]
}

http_status() {
    local method=$1 path=$2 auth=${3:-}
    exec 8<>/dev/tcp/127.0.0.1/9090
    printf '%s %s HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n%s\r\n' "$method" "$path" "$auth" >&8
    read -r protocol code rest <&8
    exec 8>&-
    echo "$code"
}

cmd/install_init
if wizard_nvr_password=short cmd/install_callback; then exit 1; fi
test ! -e etc/lalmax-nvr.yaml
pw=$(head -c 24 /dev/urandom | base64)
if wizard_max_recording_gb=-1 wizard_nvr_password="$pw" cmd/install_callback; then exit 1; fi
test ! -e etc/lalmax-nvr.yaml
mkdir etc-custom
TRIM_PKGETC="$PWD/etc-custom" wizard_max_recording_gb=250 wizard_nvr_password="$pw" cmd/install_callback
grep -Eq '^ +max_recording_gb: 250$' etc-custom/lalmax-nvr.yaml
wizard_max_recording_gb="" wizard_nvr_password="$pw" cmd/install_callback
grep -Eq '^ +max_recording_gb: 100$' etc/lalmax-nvr.yaml
if grep -Fq "$pw" etc/lalmax-nvr.yaml; then exit 1; fi
auth="Authorization: Basic $(printf 'admin:%s' "$pw" | base64)"$'\r\n'
status_stopped
# A PID owned by an unrelated executable must not be reported or killed.
echo "$$" > var/lalmax-nvr.pid
status_stopped
cmd/main stop
trap 'cmd/main stop || true' EXIT
cmd/main start || { cat "$TRIM_TEMP_LOGFILE"; exit 1; }
cmd/main status
pid=$(cat var/lalmax-nvr.pid)
cmd/main start
[[ $(cat var/lalmax-nvr.pid) == "$pid" ]]
[[ $(http_status GET /) == 200 ]]
[[ $(http_status GET /api/readyz) == 200 ]]
[[ $(http_status POST /api/auth/login) == 401 ]]
[[ $(http_status POST /api/auth/login "$auth") == 200 ]]
test -s var/data/lalmax-nvr.db
for port in 1078 2121; do
    if (echo >"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then exit 1; fi
done
cmd/main stop
status_stopped
sha256sum etc/lalmax-nvr.yaml var/data/lalmax-nvr.db > snapshot
cmd/upgrade_init
cmd/upgrade_callback
cmd/install_callback
sha256sum -c snapshot
cmd/main start
[[ $(http_status POST /api/auth/login "$auth") == 200 ]]
cmd/main stop
status_stopped
echo "Native package smoke test passed ($(uname -m))"
