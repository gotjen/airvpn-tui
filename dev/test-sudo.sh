#!/usr/bin/env bash
# Test the password request with sudo, sudo-rs and doas. Needs Docker.
set -euo pipefail
cd "$(dirname "$0")/.."
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
chmod 755 "$bin"
CGO_ENABLED=0 go test -c -tags sudotest -o "$bin/elevate.test" ./internal/elevate

image() { # name, base image, setup command
  docker build -q -t "airvpn-tui-test-$1" - >/dev/null <<EOF
FROM $2
RUN $3
RUN echo 'u:goodpw' | chpasswd
USER u
EOF
}
check() { # name, base image, setup command
  image "$@" && docker run --rm --network none -e TOOL="$1" -v "$bin:/t:ro" "airvpn-tui-test-$1" \
    /t/elevate.test -test.v 2>&1 | sed "s/^/$1: /"
}
pids=()
check sudo alpine:latest "apk add -q sudo && adduser -D u && echo 'u ALL=(ALL) ALL' > /etc/sudoers.d/u" & pids+=($!)
check doas alpine:latest "apk add -q doas && adduser -D u && echo 'permit u' > /etc/doas.conf" & pids+=($!)
check sudo-rs ubuntu:26.04 "apt-get update -q && apt-get install -qy sudo-rs && useradd -m u && echo 'u ALL=(ALL) ALL' > /etc/sudoers.d/u && (command -v sudo || ln -s sudo-rs /usr/bin/sudo)" & pids+=($!)
status=0
for p in "${pids[@]}"; do wait "$p" || status=1; done
exit "$status"
