#!/usr/bin/env bash
# Make the static binary and the .deb package in dist/.
#   dev/build.sh [VERSION]
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:-0.1.0}
arch=$(go env GOARCH)
mkdir -p dist
dev/licenses.sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o dist/airvpn-tui .
command -v dpkg-deb >/dev/null || { echo "dist/airvpn-tui (no dpkg-deb, so no package)"; exit; }
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
chmod 755 "$root"
install -Dm755 dist/airvpn-tui "$root/usr/bin/airvpn-tui"
for f in README.md LICENSE THIRD_PARTY_LICENSES; do
  install -Dm644 "$f" "$root/usr/share/doc/airvpn-tui/$f"
done
mkdir "$root/DEBIAN"
cat > "$root/DEBIAN/control" <<EOF
Package: airvpn-tui
Version: $version
Architecture: $arch
Maintainer: Henry Gotjen <hgotjen@gmail.com>
Section: net
Priority: optional
Recommends: sudo | doas, ca-certificates
Description: Terminal interface that connects AirVPN with WireGuard
 Select a server and press c. It needs no daemon and no wg-quick.
EOF
# Without the program, the service for the start at boot would fail forever.
cat > "$root/DEBIAN/prerm" <<'EOF'
#!/bin/sh
set -e
if [ "$1" = remove ] && [ -e /etc/systemd/system/airvpn-tui.service ]; then
  systemctl disable --now airvpn-tui.service || true
  rm -f /etc/systemd/system/airvpn-tui.service /etc/airvpn-tui/boot.json
  rmdir /etc/airvpn-tui 2>/dev/null || true
  systemctl daemon-reload || true
fi
EOF
chmod 755 "$root/DEBIAN/prerm"
dpkg-deb --root-owner-group --build "$root" "dist/airvpn-tui_${version}_$arch.deb"
