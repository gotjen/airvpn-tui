# airvpn-tui

Terminal interface for AirVPN with WireGuard. Linux only.

## Requirements

- Kernel with WireGuard and nftables
- `sudo` or `doas`
- AirVPN API key (airvpn.org: Client Area, API settings)
- For split tunneling: cgroup v2; for services: systemd 255 or later

## Installation

Build (Go 1.26):

```
dev/build.sh
```

Debian, Ubuntu:

```
sudo apt install ./dist/airvpn-tui_0.1.0_amd64.deb
```

Other distributions:

```
sudo install -m 755 dist/airvpn-tui /usr/local/bin/
```

## Usage

```
airvpn-tui                  open the interface
airvpn-tui up [SERVER]      connect; SERVER is a name or a country (ch)
airvpn-tui down             disconnect
airvpn-tui status           show the connection; exit code 1 if it is off
airvpn-tui run -- COMMAND   start a command under the split tunnel rule
airvpn-tui version          show the version
airvpn-tui -h, --help       show the usage
```

The first start asks for the API key. The first connection makes an AirVPN device with the hostname of the PC.

The VPN stays on after you close the interface. It does not start at boot.

If the PC restarts while the VPN is on and Tailscale is in use, run `airvpn-tui down` to restore the Tailscale DNS setting.

## Controls

| Key | Action |
|---|---|
| `j` `k`, arrows | move |
| `h` `l`, Tab, `1`-`5` | change the panel |
| Enter, Space | connect, open or close a group, or change the item |
| `d` | disconnect |
| `a` | apply changed options |
| `/` | filter |
| `s` | sort: name (tree), load or users (list) |
| `f` | favorite |
| `u` | read the handshake (root) |
| `r` | refresh |
| `?` | help |
| `q` | close |

## Files

- Secrets: system keyring, or `~/.config/airvpn-tui/secrets.json` (mode 0600)
- Options: `~/.config/airvpn-tui/options.json`
- State: `/var/lib/airvpn-tui/state.json`

## Tests

```
go test ./...
dev/test-netns.sh   # tunnel, in a container
dev/test-sudo.sh    # password request, in containers
dev/test-live.sh    # real AirVPN connection, in a container
```
