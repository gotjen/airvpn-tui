# AirVPN API probe

Findings from probing `https://airvpn.org/api/<service>/` (2026-12-21).

## Auth
- Send the key as a header: `API-KEY: $AIRVPN_API_KEY` (from `~/.ssh/airvpn.apikey`).
- `status/`, `whatismyip/`, `dns_lists/` work without a key.
- `/api/` itself redirects to `/apisettings/` (web UI, login required).

## Endpoints
| Service | Key? | Notes |
|---|---|---|
| `status/` | no | 251 servers: load, health, `ip_v4_in1..4`, `ip_v6_in1..4`; also countries/continents/routing |
| `whatismyip/` | no | Your IP, geo, ASN, whether it's AirVPN |
| `userinfo/` | yes | Account: premium, expiration, credits, connected. `sessions`: per session device, server, exit IPs, start time, bytes, speed (from the server side). The list has a delay of approximately 10 s, and old sessions stay longer |
| `notification/` | yes | `{"result":"ok"}` (nothing pending) |
| `server/?name=X` | yes | Traffic/stat time series for one server (large) |
| `devices/` | yes | List of devices with public key and tunnel IPs. `action=add` returns an `id`, ignores a name, and makes "New device". `action=modify&id=..&name=..` renames it. Status changes from `create` to `ready`. Servers accept the keys some seconds later. `action=renew&id=..` gives new keys and new tunnel IPs after 5 to 10 s, and `renew_counter` increases. `action=delete&id=..` removes the device. A delete while the status is `create` gets lost, so wait for `ready` |
| `dns_lists/` | no | Catalog of 24 DNS blocklists; `?code=<id>` dumps one (see below) |
| `generator/` | yes | Config generator (see below) |
| `disconnect/` | yes | `server=<name>` ends the sessions on that server. `device=<name>` is documented, but ended 0 sessions in tests with two devices (2026-12-22). **An unknown parameter is ignored, and all sessions end** |

## WireGuard config generation: works
```
curl -H "API-KEY: $AIRVPN_API_KEY" -G https://airvpn.org/api/generator/ \
  --data-urlencode system=linux --data-urlencode servers=Achernar \
  --data-urlencode protocols=wireguard_1_udp_1637
```
Returns a complete wg-quick `.conf` that includes the PrivateKey and PresharedKey.

- `protocols=wireguard_<entry>_udp_<port>`. Working combinations: entry 1 with ports 1637 and 47107; entry 3 with ports 1637, 47107 and 51820. Entries 2 and 4, port 443 and TCP don't work.
- `servers`: a server name, country code (`ch`), continent (`europe`), `earth`, or a comma-separated list of these. Areas resolve to DNS endpoints (`ch.vpn.airdns.org`).
- Output: one file is returned as the raw `.conf`. Several files are returned as JSON, with each config's text in `.files_qrcode{filename: conf}`. `download=zip` returns a zip.
- Options: `device=<name>`, `iplayer_entry=ipv4|ipv6`, `iplayer_exit=both|ipv4`, `wireguard_mtu` (default 1320), `wireguard_persistent_keepalive` (default 15).
- Keys are stored per device on AirVPN's side, so every generated config contains the same private key.
- All servers use the same public key and preshared key for a device. Only the endpoint changes.
- An unknown `device` gives no error. The reply contains the keys of the `Default` device.
- An invalid combination returns `{"error":"Unexpected, zero files in package..."}`.

Script: `./airvpn-wg-gen.sh [-e 1|3] [-p port] [-6] [-4] [-m mtu] [-k keepalive] [-d device] [-o outdir] SERVER_OR_AREA...`
Writes `.conf` files with owner-only permissions (600).

## DNS blocklists
```
curl -s "https://airvpn.org/api/dns_lists/?code=air_porn" | jq -r '.items[].match'
```
- Format: `{"items":[{"match":"<domain>","type":"domain"}...]}`. `air_porn` has 469,551 entries (about 41 MB of JSON).
- Other parameter names (`name`, `list`, `id`) are ignored and just return the catalog. `format=text` gives flattened `items.N.match=` lines.

## Files
- `raw/`: endpoint responses
- `dns/`: dumped `air_porn` list

## Onion address

`https://airvpn3epnw2fnsbx5x2ppzjs6vxtdarldas7wjyqvhscj7x43fxylqd.onion/api/` comes from the `onion-location` header of airvpn.org. It has a valid TLS certificate. `http` redirects to `https`. `whatismyip` sees no address there.

## DNS blocklists

`dns_lists/` only describes the lists. No API service was found that changes the DNS settings of an account or device (2026-12-22).
