#!/usr/bin/env bash
# Connect to the real AirVPN from a container. The network of this PC does not
# change. Needs Docker, and the API key file (default: ~/.ssh/airvpn.apikey).
# It uses the device with the hostname of this PC. Do not run it while that
# device is connected.
set -euo pipefail
cd "$(dirname "$0")/.."
key=${AIRVPN_KEYFILE:-$HOME/.ssh/airvpn.apikey}
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
CGO_ENABLED=0 go build -o "$bin/airvpn-tui" .
docker run --rm --hostname "$(hostname -s)" --cap-add NET_ADMIN --cap-add SYS_ADMIN \
  --security-opt apparmor=unconfined --sysctl net.ipv6.conf.all.disable_ipv6=0 \
  --tmpfs /root -v "$key:/key:ro" -v "$bin:/t:ro" alpine:latest sh -euc '
    mkdir -p /root/.ssh && cp /key /root/.ssh/airvpn.apikey
    ip() { timeout 10 wget -qO- "https://airvpn.org/api/whatismyip/" | grep -oE "\"(ip|airvpn)\": ?[^,]*" | tr "\n" " "; echo; }
    echo "before:  $(ip)"
    /t/airvpn-tui up "${1:-ch}"
    echo "tunnel:  $(ip)"
    echo "DNS:     $(cat /etc/resolv.conf | tr "\n" " ")"
    . /key; timeout 10 wget -qO- --header "API-KEY: $AIRVPN_API_KEY" https://airvpn.org/api/userinfo/ | sed -n "/sessions/,\$p"
    /t/airvpn-tui up "${2:-nl}"
    echo "changed: $(ip)"
    /t/airvpn-tui down
    echo "after:   $(ip)"
    /t/airvpn-tui status || true
  ' sh "$@"
