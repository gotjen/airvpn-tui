# airvpn-tui

Terminal interface for AirVPN with WireGuard. Linux only.

![status pane](./screenshot/status.png)
## Requirements

- Kernel with WireGuard and nftables
- `sudo` or `doas`
- AirVPN API key: <https://airvpn.org/apisettings/>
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

To use a different account, press `o` in the Account panel, then enter the new API key. A logout disconnects the VPN, stops the start at boot, and deletes the API key and the WireGuard keys from the PC. It does not delete exported `.conf` files (see Export): they contain the private key, so delete them yourself. It does not change the AirVPN account: its devices stay, and the API key stays valid until you delete it on airvpn.org.

The VPN stays on after you close the interface. To start it at boot, use `Start at boot` in the Options panel. This needs systemd and an installed program (see Installation).

If the PC restarts while the VPN is on and Tailscale is in use, run `airvpn-tui down` to restore the Tailscale DNS setting.

If Tor operates on the PC (port 9050 or 9150), API requests use the onion address of AirVPN. To change this, use `API address` in the Options panel.

The AirVPN API cannot change DNS blocklists. Change them on airvpn.org.

## Controls

| Key | Action |
|---|---|
| `j` `k`, arrows | move; in the Status panel: scroll |
| `h` `l`, Tab, `1`-`5` | change the panel |
| `c` | connect to the selected server |
| Enter, Space | open or close a group, or change an option |
| `n` `e` `w` `x` | Account panel: new device, rename, renew the keys, delete the device or end the session |
| `e` | Status panel: export a `.conf` file (see Export) |
| `i` `o` | Account panel: log in with an API key, log out |
| `d` | disconnect |
| `a` | apply changed options |
| `/` | filter |
| `s` | sort: name (tree), load or users (list) |
| `f` | favorite |
| `u` | read the handshake (root) |
| `r` | refresh |
| `?` | help |
| `q` | close |

## Export

In the Status panel, `e` writes a config for `wg-quick` to `/etc/wireguard`. It does not change the network. It uses the server that is selected in the Servers panel. If no server is selected, it uses the connected server, or the last one. It uses the current options, but `wg-quick` has no kill switch or split tunnel.

```
sudo wg-quick up NAME
```

The file has the keys of the device of this PC. If you renew the keys, export it again. Disconnect this tool before you use the file.

## Files

- Secrets: system keyring, or `~/.config/airvpn-tui/secrets.json` (mode 0600)
- Options: `~/.config/airvpn-tui/options.json`
- State: `/var/lib/airvpn-tui/state.json` (no secrets)
- Start at boot: `/etc/airvpn-tui/boot.json` (keys, only for root), `/etc/systemd/system/airvpn-tui.service`

The kernel gets the WireGuard config directly. There is no `.conf` file.

## Tests

```
go test ./...
dev/test-netns.sh   # tunnel, in a container
dev/test-sudo.sh    # password request, in containers
dev/test-live.sh    # real AirVPN connection, in a container
```

## License

MIT. See [LICENSE](LICENSE).

The binary contains code from other projects. See [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES). `dev/build.sh` updates this file. The interface shows all license texts in the Status panel, below the connection data.
