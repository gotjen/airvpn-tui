#!/usr/bin/env bash
# Test the tunnel in a container that has no access to the network of this PC.
# Needs Docker. Arguments go to the test program, for example: -test.run Split
set -euo pipefail
cd "$(dirname "$0")/.."
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
CGO_ENABLED=0 go test -c -tags netns -o "$bin/tunnel.test" ./internal/tunnel
run() {
  docker run --rm --network none --cap-add NET_ADMIN --cap-add SYS_ADMIN \
    --security-opt apparmor=unconfined --sysctl net.ipv6.conf.all.disable_ipv6=0 \
    -e AIRVPN_NETNS_TEST=1 -v "$bin:/t:ro" alpine:latest \
    sh -c 'mount -o remount,rw /sys/fs/cgroup && mount -o remount,rw /proc/sys && exec /t/tunnel.test -test.v "$@"' sh "$@"
}
if (($#)); then run "$@"; exit; fi
# The containers do not depend on each other, so run two parts together.
run -test.run 'Split|Scope' & split=$!
status=0
run -test.skip 'Split|Scope' || status=1
wait "$split" || status=1
exit "$status"
