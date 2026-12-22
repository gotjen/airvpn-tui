#!/usr/bin/env bash
# Test tool: restores the network automatically if a live test goes wrong.
# It needs no airvpn-tui. It is not part of the package.
#   sudo dev/deadman.sh arm [SECONDS]   start the timer (default: 180)
#   sudo dev/deadman.sh cancel          stop the timer; the VPN stays as it is
#   sudo dev/deadman.sh restore         restore now
set -uo pipefail
unit=airvpn-tui-deadman
copy=/run/$unit.sh
dns=/run/$unit.accept-dns
state=/var/lib/airvpn-tui/state.json
((EUID == 0)) || { echo "run this with sudo" >&2; exit 1; }

arm() {
  local seconds=${1:-180}
  [[ $seconds =~ ^[0-9]+$ ]] || { echo "invalid time: $seconds" >&2; exit 1; }
  if [[ -e $state ]]; then echo "disconnect first; the deadman saves the state without the VPN" >&2; exit 1; fi
  rm -f "$dns"
  if command -v tailscale >/dev/null && tailscale debug prefs 2>/dev/null | grep -q '"CorpDNS": true'; then touch "$dns"; fi
  # systemd runs a copy, which only root can change.
  install -m 0700 "$0" "$copy" || exit 1
  systemctl stop "$unit.timer" 2>/dev/null
  systemd-run --quiet --collect --unit="$unit" --on-active="$seconds" "$copy" restore || exit 1
  echo "The network goes back to normal in $seconds seconds. To stop this: sudo $0 cancel"
}

cancel() { systemctl stop "$unit.timer" && rm -f "$copy" "$dns" && echo "The timer is off."; }

restore() {
  if grep -qs '"restore_src_valid_mark":true' "$state"; then sysctl -qw net.ipv4.conf.all.src_valid_mark=0; fi
  ip link del airvpn0 2>/dev/null
  for family in -4 -6; do
    ip "$family" rule flush protocol 161 2>/dev/null
    ip "$family" route flush table 41820 2>/dev/null
  done
  nft delete table inet airvpn_tui 2>/dev/null
  if grep -qs airvpn-tui.resolv.conf /proc/self/mountinfo; then umount /etc/resolv.conf; fi
  if command -v resolvconf >/dev/null; then resolvconf -d airvpn0 -f 2>/dev/null; fi
  if ls /run/systemd/system/*.service.d/50-airvpn-tui.conf >/dev/null 2>&1; then
    rm -f /run/systemd/system/*.service.d/50-airvpn-tui.conf
    systemctl daemon-reload
  fi
  if command -v resolvectl >/dev/null; then resolvectl revert tailscale0 2>/dev/null; fi
  if [[ -e $dns ]]; then tailscale set --accept-dns=true; fi
  rm -f "$state" /run/airvpn-tui.resolv.conf "$dns" "$copy"
  echo "The network is back to normal."
}

case ${1:-} in
  arm) arm "${2:-}" ;;
  cancel) cancel ;;
  restore) restore ;;
  *) sed -n '2,6p' "$0"; exit 2 ;;
esac
