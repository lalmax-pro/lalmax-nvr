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

# Run in the disposable network namespace. A successful IPv4 connection alone
# is insufficient: Linux can accept it on a dual-stack IPv6 socket.
check_listeners() {
    local table state port hex
    for table in tcp udp; do
        local ports=(4888)
        state=07 # UDP UNCONN
        if [[ $table == tcp ]]; then
            ports+=(9090 12090 18080 15544)
            state=0A # TCP LISTEN
        fi
        for port in "${ports[@]}"; do
            printf -v hex '%04X' "$port"
            if ! grep -Eq "^[[:space:]]*[0-9]+: [[:xdigit:]]+:$hex [^ ]+ $state " "/proc/net/$table"; then
                echo "Missing IPv4 listener: $port/$table" >&2
                return 1
            fi
        done
        if [[ -e /proc/net/${table}6 ]]; then
            if ! awk -v state="$state" '$4 == state { print "Unexpected IPv6 listener:", FILENAME, $2; failed=1 } END { exit failed }' "/proc/net/${table}6"; then
                return 1
            fi
        fi
    done
    # Reject any non-loopback bind, even if a second listener uses loopback.
    local flv_port
    printf -v flv_port '%04X' 18080
    awk -v port="$flv_port" '$4 == "0A" && $2 ~ (":" port "$") && $2 != "0100007F:" port {
        print "Unexpected external lal HTTP listener:", $2
        exit 1
    }' /proc/net/tcp || return 1
    echo "IPv4 listeners OK: TCP 9090 12090 15544 4888, UDP 4888. TCP 18080 loopback only. No IPv6 listeners."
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
check_listeners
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
check_listeners
[[ $(http_status POST /api/auth/login "$auth") == 200 ]]
cmd/main stop
status_stopped
echo "Native package smoke test passed ($(uname -m))"
