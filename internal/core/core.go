// Package core joins the API, the store and the tunnel. The interface and the
// commands use it.
package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"airvpn-tui/internal/api"
	"airvpn-tui/internal/elevate"
	"airvpn-tui/internal/split"
	"airvpn-tui/internal/store"
	"airvpn-tui/internal/tunnel"
)

// ErrNoKey means that the user must supply an API key.
var ErrNoKey = errors.New("no API key; start airvpn-tui without a command to set it")

// newDeviceTries is the number of additional tries of 10 seconds each.
const newDeviceTries = 5

type Core struct {
	API   *api.Client
	Store *store.Store
}

func New() (*Core, error) {
	st, err := store.Open()
	if err != nil {
		return nil, err
	}
	return &Core{API: api.New(""), Store: st}, nil
}

// LoadKey reads the key from the store, or from the old key file. The path of
// the old file is not empty if the key came from there.
func (c *Core) LoadKey(ctx context.Context) (oldFile string, err error) {
	key, err := c.Store.APIKey()
	if err == nil {
		c.API.SetKey(key)
		return "", nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	path := store.OldKeyFile()
	key, err = store.ReadOldKey(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoKey
	}
	if err != nil {
		return "", err
	}
	return path, c.SetKey(ctx, key)
}

// SetKey tests a key and then stores it.
func (c *Core) SetKey(ctx context.Context, key string) error {
	key = strings.TrimSpace(key)
	c.API.SetKey(key)
	if _, err := c.API.UserInfo(ctx); err != nil {
		c.API.SetKey("")
		return err
	}
	return c.Store.SetAPIKey(key)
}

// SelectAddress uses the onion address if Tor operates on this PC, unless the
// options forbid it.
func (c *Core) SelectAddress(o store.Options) {
	if o.NoOnion {
		c.API.UseOnion("")
	} else {
		c.API.UseOnion(api.FindTor())
	}
}

// RenameDevice also changes the options and the stored keys if the device is
// the one of this PC.
func (c *Core) RenameDevice(ctx context.Context, d api.Device, name string) error {
	if err := c.API.RenameDevice(ctx, d.ID, name); err != nil {
		return err
	}
	k, err := c.Store.DeviceKeys()
	if errors.Is(err, store.ErrNotFound) || err == nil && k.Device != d.Name {
		return nil
	}
	if err != nil {
		return err
	}
	k.Device = name
	return c.Store.SetDeviceKeys(k)
}

// RenewDevice replaces the keys of a device on the account. If the device is
// the one of this PC, it also gets the new keys.
func (c *Core) RenewDevice(ctx context.Context, d api.Device, own bool, server string) error {
	if err := c.API.RenewDevice(ctx, d); err != nil || !own {
		return err
	}
	_, _, err := c.keys(ctx, d.Name, server, true)
	return err
}

// Servers downloads the server list and updates the cache.
func (c *Core) Servers(ctx context.Context) ([]api.Server, error) {
	list, err := c.API.Servers(ctx)
	if err != nil {
		return nil, err
	}
	return list, c.Store.CacheServers(list)
}

// keys returns the WireGuard keys of the device. It makes the device on the
// account if necessary.
func (c *Core) keys(ctx context.Context, device, server string, refresh bool) (d store.DeviceKeys, created bool, err error) {
	if device == "" {
		return d, false, errors.New("no device name")
	}
	if !refresh {
		d, err := c.Store.DeviceKeys()
		if err == nil && d.Device == device {
			return d, false, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return d, false, err
		}
	}
	dev, err := c.API.FindDevice(ctx, device)
	if errors.Is(err, api.ErrNoDevice) {
		created = true
		dev, err = c.API.AddDevice(ctx, device)
	}
	if err != nil {
		return d, created, err
	}
	cfg, err := c.API.Generate(ctx, dev, server)
	if err != nil {
		return d, created, err
	}
	d = store.DeviceKeys{Device: device, Config: cfg}
	return d, created, c.Store.SetDeviceKeys(d)
}

// Spec joins the keys, the options and one server.
func Spec(k store.DeviceKeys, o store.Options, s api.Server, apps []split.App) tunnel.Spec {
	addrs, dns := k.Config.Addresses, k.Config.DNS
	if o.ExitIPv4Only {
		addrs, dns = onlyIPv4(addrs), onlyIPv4(dns)
	}
	return tunnel.Spec{
		Keys: tunnel.Keys{Private: k.Config.PrivateKey, Preshared: k.Config.PresharedKey, Public: k.Config.PublicKey},
		Config: tunnel.Config{
			Server: s.Name, Country: s.Country, Device: k.Device,
			Endpoint:  net.JoinHostPort(s.EntryIP(o.Entry, o.EntryIPv6), strconv.Itoa(o.Port)),
			Addresses: addrs, DNS: dns, MTU: o.MTU, Keepalive: o.Keepalive,
			KillSwitch: o.KillSwitch, ExitDirect: o.ExitDirect,
			SplitMode: o.SplitMode, Services: o.SplitServices, Apps: apps,
		},
	}
}

func onlyIPv4(in []string) []string {
	var out []string
	for _, a := range in {
		if !strings.Contains(a, ":") {
			out = append(out, a)
		}
	}
	return out
}

// Connect connects, changes the server, or applies changed options.
func (c *Core) Connect(ctx context.Context, h *elevate.Helper, o store.Options, s api.Server, apps []split.App) error {
	k, created, err := c.keys(ctx, o.Device, s.Name, false)
	if err != nil {
		return err
	}
	err = h.Up(Spec(k, o, s, apps))
	// The servers get the keys of a new device after some seconds.
	for i := 0; i < newDeviceTries && created && errors.Is(err, tunnel.ErrNoHandshake) && ctx.Err() == nil; i++ {
		err = h.Up(Spec(k, o, s, apps))
	}
	if errors.Is(err, tunnel.ErrNoHandshake) && !created {
		// The keys on the account can be new. Get them, and try one time more.
		fresh, _, kerr := c.keys(ctx, o.Device, s.Name, true)
		if kerr == nil && fresh.Config.PrivateKey != k.Config.PrivateKey {
			err = h.Up(Spec(fresh, o, s, apps))
		}
	}
	c.API.ResetConnections()
	return err
}

// EnableBoot starts the VPN with this server at each boot.
func (c *Core) EnableBoot(ctx context.Context, h *elevate.Helper, o store.Options, s api.Server) error {
	k, _, err := c.keys(ctx, o.Device, s.Name, false)
	if err != nil {
		return err
	}
	spec := Spec(k, o, s, nil)
	return h.Boot(&spec)
}

// Export writes a wg-quick config for this server.
func (c *Core) Export(ctx context.Context, h *elevate.Helper, o store.Options, s api.Server, name string, replace bool) error {
	k, _, err := c.keys(ctx, o.Device, s.Name, false)
	if err != nil {
		return err
	}
	return h.Export(Spec(k, o, s, nil), name, replace)
}

// Disconnect removes the local tunnel. The VPN is off after that. Release is a
// separate step, because it needs the network and can fail.
func (c *Core) Disconnect(h *elevate.Helper) error {
	defer c.API.ResetConnections()
	return h.Down()
}

// Release ends the AirVPN session. It does nothing if a different device uses
// the same server, because the API would end that session too. The old session
// then ends by itself.
func (c *Core) Release(ctx context.Context, device, server string) error {
	if !c.API.HasKey() {
		return ErrNoKey
	}
	u, err := c.API.UserInfo(ctx)
	if err != nil || api.SharedServer(u.Sessions, device, server) {
		return err
	}
	_, err = c.API.Disconnect(ctx, server)
	return err
}

// FindServer accepts a server name, or a country code or name. For a country
// it selects the healthy server with the lowest load.
func FindServer(list []api.Server, query string) (api.Server, error) {
	var best *api.Server
	for i, s := range list {
		if strings.EqualFold(s.Name, query) {
			return s, nil
		}
		if (strings.EqualFold(s.CountryCode, query) || strings.EqualFold(s.Country, query)) &&
			s.Health == "ok" && (best == nil || s.Load < best.Load) {
			best = &list[i]
		}
	}
	if best == nil {
		return api.Server{}, fmt.Errorf("no server or country %q", query)
	}
	return *best, nil
}
