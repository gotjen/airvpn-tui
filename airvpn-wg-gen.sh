#!/usr/bin/env bash
# Generate AirVPN WireGuard configs via https://airvpn.org/api/generator/
# Usage: airvpn-wg-gen.sh [-e entry(1|3)] [-p port] [-6 entry via IPv6] [-4 IPv4-only tunnel] [-m mtu] [-k keepalive] [-d device] [-o outdir] SERVER_OR_AREA [...]
#   SERVER_OR_AREA: server name (Achernar), country code (ch), continent (europe), or earth
# Example: airvpn-wg-gen.sh -p 47107 -o ./confs Achernar Alhena ch
set -euo pipefail
: "${AIRVPN_API_KEY:?set this variable to your key from https://airvpn.org/apisettings/}"

entry=1 port=1637 entry_ip=ipv4 exit_ip=both device=Default outdir=. mtu=1320 keepalive=15
while getopts "e:p:64d:o:m:k:" o; do case $o in
  e) entry=$OPTARG;; p) port=$OPTARG;; 6) entry_ip=ipv6;; 4) exit_ip=ipv4;;
  d) device=$OPTARG;; o) outdir=$OPTARG;; m) mtu=$OPTARG;; k) keepalive=$OPTARG;;
  *) sed -n '2,5p' "$0"; exit 2;; esac; done
shift $((OPTIND-1)); [[ $# -gt 0 ]] || { sed -n '2,5p' "$0"; exit 2; }

umask 077; mkdir -p "$outdir"
servers=$(IFS=,; echo "$*")
resp=$(curl -fsS -H "API-KEY: $AIRVPN_API_KEY" -G https://airvpn.org/api/generator/ \
  --data-urlencode system=linux --data-urlencode download=auto \
  --data-urlencode "servers=$servers" \
  --data-urlencode "protocols=wireguard_${entry}_udp_${port}" \
  --data-urlencode "device=$device" \
  --data-urlencode "iplayer_entry=$entry_ip" --data-urlencode "iplayer_exit=$exit_ip" \
  --data-urlencode "wireguard_mtu=$mtu" --data-urlencode "wireguard_persistent_keepalive=$keepalive")

# Multi-file responses are JSON with full config text under .files_qrcode;
# a single-file response is the raw .conf.
if jq -e . >/dev/null 2>&1 <<<"$resp"; then
  if jq -e '.files_qrcode' >/dev/null <<<"$resp"; then
    jq -r '.files_qrcode | keys[]' <<<"$resp" | while read -r f; do
      jq -r --arg f "$f" '.files_qrcode[$f]' <<<"$resp" > "$outdir/$f"; echo "$outdir/$f"; done
  else
    echo "API error: $(jq -r '.error // .result' <<<"$resp")" >&2; exit 1
  fi
else
  f="$outdir/AirVPN_${servers//,/_}_UDP-${port}-Entry${entry}.conf"
  printf '%s\n' "$resp" > "$f"; echo "$f"
fi
