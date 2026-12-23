# airvpn-tui

Terminal interface for AirVPN on Linux. Manage your account, configuration files and connection.

Your API key is kept in the system keyring. No telemetry: the program contacts only AirVPN, and uses the .onion address if Tor is running.

![status pane](./screenshot/status.png)

## Features

- Easy to navigate TUI with arrow key and vim bindings
- Browse and connect to AirVPN servers
- Split tunnel for apps and services
- Kill switch to prevent leaks (optional)
- Connection options: port, entry, IPv4/6, MTU, keepalive
- Manage AirVPN devices and sessions
- Export configs for `wg-quick`
- Works with Tailscale, also as an exit node

## Requirements

- Kernel with WireGuard and nftables
- `sudo` or `doas`, or root
- AirVPN API key: <https://airvpn.org/apisettings/>
- For split tunneling: cgroup v2; for services: systemd 255 or later

## Installation

Build (Go 1.26):

```
./dev/build.sh
```

Debian, Ubuntu:

```
sudo apt install ./dist/airvpn-tui_*_amd64.deb
```

Other distributions:

```
sudo install -m 755 dist/airvpn-tui /usr/local/bin/
```

## Usage

Run `airvpn-tui` and enter your API key. Select a server and press `c` to connect, `d` to disconnect. The VPN stays on after you close the interface.

Move between panels with `1`-`5`, and press `?` for all keys.

### Servers

Servers are grouped by continent, country and city. Enter opens a group.

- `/` filters by name or place
- `s` sorts by name, load or users
- `f` marks a favorite, shown at the top

### Split tunnel

Choose which apps and services use the VPN. Enter changes the mode or selects an item, `a` applies the changes.

- **off**: all traffic uses the VPN
- **exclude**: selected items bypass the VPN
- **include**: only selected items use the VPN; DNS stays outside

Services stay selected. Apps must be selected again after they restart, or started with `airvpn-tui run -- COMMAND`.

### Options

Enter changes a value, `a` applies the changes to the active connection.

| Option | Purpose |
|---|---|
| Kill switch | block traffic outside the tunnel, except LAN, DHCP and Tailscale |
| Port, Entry | try another if a network blocks the connection |
| Connect with | IPv4 or IPv6 to the server |
| Tunnel carries | IPv4 + IPv6, or IPv4 only (blocks IPv6) |
| MTU | decrease if some pages do not load |
| Keepalive | keep the connection open through NAT |
| Exit node traffic | send Tailscale exit node traffic through the VPN or direct |
| Start at boot | start the last connection at boot (systemd) |
| API address | use the .onion address if Tor is running, or always airvpn.org |

DNS blocklists can only be changed on airvpn.org.

### Account

Shows your devices and active sessions. The first connection adds this PC as a device, named after its hostname.

- `n` new device, `e` rename, `w` renew keys
- `x` delete a device or end a session
- `o` log out, `i` log in

Logging out disconnects the VPN and removes your keys from this PC, except in exported configs. Your AirVPN account does not change.

### Export

In the Status panel, `e` saves a config for the selected server to `/etc/wireguard`, for use with `wg-quick`. It contains your private key, and has no kill switch or split tunnel. Disconnect airvpn-tui before you use it.

### Command line

```
airvpn-tui up [SERVER]      connect; SERVER is a name or a country (ch)
airvpn-tui down             disconnect
airvpn-tui status           show the connection; exit code 1 if it is off
airvpn-tui run -- COMMAND   start a command under the split tunnel rule
```

If the PC restarts while connected with Tailscale in use, run `airvpn-tui down` to restore the Tailscale DNS setting.

## Files

- Secrets: system keyring, or `~/.config/airvpn-tui/secrets.json` (mode 0600) if there is none
- Options: `~/.config/airvpn-tui/options.json`
- State: `/var/lib/airvpn-tui/state.json` (no secrets)
- Start at boot: `/etc/airvpn-tui/boot.json` (contains keys, root only), `/etc/systemd/system/airvpn-tui.service`

## Tests

```
go test ./...
dev/test-netns.sh   # tunnel, in a container
dev/test-sudo.sh    # password request, in containers
dev/test-live.sh    # real AirVPN connection, in a container
```

## License

[MIT](LICENSE). The binary contains code from [other projects](THIRD_PARTY_LICENSES).
