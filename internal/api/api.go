// Package api is a small client for the AirVPN HTTP API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	DefaultBase    = "https://airvpn.org/api/"
	onionBase      = "https://airvpn3epnw2fnsbx5x2ppzjs6vxtdarldas7wjyqvhscj7x43fxylqd.onion/api/"
	whatIsMyIP     = "whatismyip"
	requestTimeout = 15 * time.Second
	onionTimeout   = 45 * time.Second
	torDial        = 300 * time.Millisecond
	pingAfter      = 4 * time.Second
	pingTimeout    = 4 * time.Second
	idleTimeout    = 90 * time.Second
	maxBody        = 8 << 20
	devicePoll     = 4 * time.Second
	devicePolls    = 15
)

// ErrNoDevice means that the account has no device with the requested name.
var ErrNoDevice = errors.New("device not found on the AirVPN account")

// ErrOnion means that the onion address did not answer.
var ErrOnion = errors.New("the onion address of AirVPN does not answer")

type Client struct {
	Base string
	key  atomic.Pointer[string] // Background work can change it.
	http atomic.Pointer[http.Client]
	tor  atomic.Pointer[http.Client] // Not nil: use the onion address.
	poll time.Duration
}

func New(key string) *Client {
	c := &Client{Base: DefaultBase, poll: devicePoll}
	c.SetKey(key)
	c.ResetConnections()
	return c
}

func (c *Client) SetKey(key string) { c.key.Store(&key) }
func (c *Client) HasKey() bool      { return *c.key.Load() != "" }

// WithKey returns a client with a different key and the same address.
func (c *Client) WithKey(key string) *Client {
	n := New(key)
	n.Base, n.poll = c.Base, c.poll
	n.tor.Store(c.tor.Load())
	return n
}

func newHTTP(proxy func(*http.Request) (*url.URL, error), timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:               proxy,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: timeout,
			IdleConnTimeout:     idleTimeout,
			// Find dead connections, for example after a change of the exit.
			HTTP2: &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingTimeout},
		},
		// A redirect could carry the API key to a different host.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the API sent a redirect; refused to protect the key")
		},
	}
}

// ResetConnections makes new requests use new connections. Call it after a
// route change: an HTTP/2 connection through the old route does not answer,
// and a request that is active keeps it in use.
func (c *Client) ResetConnections() {
	if old := c.http.Swap(newHTTP(http.ProxyFromEnvironment, requestTimeout)); old != nil {
		old.CloseIdleConnections()
	}
}

// UseOnion sends requests to the onion address through a Tor SOCKS port. An
// empty port goes back to the normal address.
func (c *Client) UseOnion(socks string) {
	if socks == "" {
		c.tor.Store(nil)
		return
	}
	// The proxy gets the host name, so no DNS request leaves this PC.
	c.tor.Store(newHTTP(http.ProxyURL(&url.URL{Scheme: "socks5h", Host: socks}), onionTimeout))
}

func (c *Client) OnionInUse() bool { return c.tor.Load() != nil }

// FindTor returns the SOCKS port of a local Tor, or an empty string.
func FindTor() string {
	for _, addr := range []string{"127.0.0.1:9050", "127.0.0.1:9150"} { // Service, browser.
		if isSOCKS(addr) {
			return addr
		}
	}
	return ""
}

func isSOCKS(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, torDial)
	if err != nil {
		return false
	}
	defer conn.Close()
	if conn.SetDeadline(time.Now().Add(torDial)) != nil {
		return false
	}
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil { // Version 5, no password.
		return false
	}
	reply := make([]byte, 2)
	_, err = io.ReadFull(conn, reply)
	return err == nil && reply[0] == 5 && reply[1] == 0
}

// get sends a request. If a request that changes nothing gets no answer, it
// tries one time more on a new connection.
func (c *Client) get(ctx context.Context, service string, auth bool, params url.Values) ([]byte, error) {
	body, err := c.try(ctx, service, auth, params)
	var network *url.Error
	readOnly := service != "disconnect" && !params.Has("action")
	if readOnly && errors.As(err, &network) && ctx.Err() == nil && !c.OnionInUse() {
		c.ResetConnections()
		body, err = c.try(ctx, service, auth, params)
	}
	if errors.As(err, &network) {
		reason := network.Err
		if network.Timeout() {
			reason = errors.New("no answer in time")
		}
		if c.OnionInUse() && service != whatIsMyIP {
			return nil, fmt.Errorf("%w (%w)", ErrOnion, reason)
		}
		err = reason // The URL is long and does not help.
	}
	if err != nil {
		return nil, fmt.Errorf("AirVPN API %s: %w", service, err)
	}
	return body, nil
}

func (c *Client) try(ctx context.Context, service string, auth bool, params url.Values) ([]byte, error) {
	base, client := c.Base, c.http.Load()
	// Through Tor, whatismyip cannot see the address of this PC.
	if tor := c.tor.Load(); tor != nil && service != whatIsMyIP {
		base, client = onionBase, tor
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+service+"/?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "airvpn-tui")
	if auth {
		if !c.HasKey() {
			return nil, errors.New("no API key")
		}
		req.Header.Set("API-KEY", *c.key.Load())
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, &url.Error{Op: "Get", URL: service, Err: err}
	}
	// Errors can arrive with status 200, so always look at the body.
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return nil, errors.New(e.Error)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func (c *Client) getJSON(ctx context.Context, service string, auth bool, params url.Values, out any) error {
	body, err := c.get(ctx, service, auth, params)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("AirVPN API %s: unexpected reply: %w", service, err)
	}
	return nil
}

type Server struct {
	Name        string `json:"public_name"`
	Country     string `json:"country_name"`
	CountryCode string `json:"country_code"`
	Location    string `json:"location"`
	Continent   string `json:"continent"`
	BW          int    `json:"bw"`
	BWMax       int    `json:"bw_max"`
	Users       int    `json:"users"`
	Load        int    `json:"currentload"`
	Health      string `json:"health"`
	Warning     string `json:"warning"`
	V4In1       string `json:"ip_v4_in1"`
	V4In3       string `json:"ip_v4_in3"`
	V6In1       string `json:"ip_v6_in1"`
	V6In3       string `json:"ip_v6_in3"`
}

// EntryIP returns the entry address for entry 1 or 3.
func (s Server) EntryIP(entry int, v6 bool) string {
	switch {
	case v6 && entry == 3:
		return s.V6In3
	case v6:
		return s.V6In1
	case entry == 3:
		return s.V4In3
	}
	return s.V4In1
}

func (c *Client) Servers(ctx context.Context) ([]Server, error) {
	var r struct {
		Servers []Server `json:"servers"`
	}
	if err := c.getJSON(ctx, "status", false, nil, &r); err != nil {
		return nil, err
	}
	if len(r.Servers) == 0 {
		return nil, errors.New("AirVPN API status: the server list is empty")
	}
	return r.Servers, nil
}

// Session is one active connection. AirVPN updates the list with a delay.
// Read and Write are from the side of the server.
type Session struct {
	Device     string `json:"device_name"`
	Server     string `json:"server_name"`
	Country    string `json:"server_country"`
	Location   string `json:"server_location"`
	ExitV4     string `json:"exit_ipv4"`
	ExitV6     string `json:"exit_ipv6"`
	Since      int64  `json:"connected_since_unix"`
	Read       uint64 `json:"bytes_read"`
	Write      uint64 `json:"bytes_write"`
	SpeedRead  uint64 `json:"speed_read"`
	SpeedWrite uint64 `json:"speed_write"`
}

// SharedServer is true if a different device has a session on this server.
func SharedServer(list []Session, device, server string) bool {
	return slices.ContainsFunc(list, func(s Session) bool { return s.Server == server && s.Device != device })
}

type UserInfo struct {
	Login    string
	Premium  bool
	DaysLeft int
	Sessions []Session
}

func (c *Client) UserInfo(ctx context.Context) (UserInfo, error) {
	var r struct {
		User struct {
			Login   string  `json:"login"`
			Premium bool    `json:"premium"`
			Days    float64 `json:"expiration_days"`
		} `json:"user"`
		Sessions []Session `json:"sessions"`
	}
	if err := c.getJSON(ctx, "userinfo", true, nil, &r); err != nil {
		return UserInfo{}, err
	}
	if r.User.Login == "" {
		return UserInfo{}, errors.New("AirVPN API userinfo: no account in the reply")
	}
	return UserInfo{r.User.Login, r.User.Premium, int(r.User.Days), r.Sessions}, nil
}

type Device struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	IPv4   string `json:"wireguard_ipv4"`
	IPv6   string `json:"wireguard_ipv6"`
	Renews int    `json:"renew_counter"`
}

// Ready is false while AirVPN makes, renews or deletes the keys. A change in
// that time can get lost.
func (d Device) Ready() bool { return d.Status == "ready" }

func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var r struct {
		Devices []Device `json:"devices"`
	}
	err := c.getJSON(ctx, "devices", true, nil, &r)
	return r.Devices, err
}

func (c *Client) FindDevice(ctx context.Context, name string) (Device, error) {
	devs, err := c.Devices(ctx)
	if err != nil {
		return Device{}, err
	}
	for _, d := range devs {
		if d.Name == name {
			return d, nil
		}
	}
	return Device{}, ErrNoDevice
}

// AddDevice makes a device and waits until its keys exist. The add action
// ignores a name, so a second call sets it.
func (c *Client) AddDevice(ctx context.Context, name string) (Device, error) {
	var r struct {
		ID string `json:"id"`
	}
	if err := c.getJSON(ctx, "devices", true, url.Values{"action": {"add"}}, &r); err != nil {
		return Device{}, err
	}
	if r.ID == "" {
		return Device{}, errors.New("AirVPN API devices: no id for the new device")
	}
	if err := c.RenameDevice(ctx, r.ID, name); err != nil {
		return Device{}, err
	}
	return c.waitDevice(ctx, r.ID, func(d Device) bool { return true })
}

// waitDevice waits until a device is ready and agrees with a condition.
func (c *Client) waitDevice(ctx context.Context, id string, ok func(Device) bool) (Device, error) {
	for range devicePolls {
		devs, err := c.Devices(ctx)
		if err != nil {
			return Device{}, err
		}
		for _, d := range devs {
			if d.ID == id && d.Ready() && ok(d) {
				return d, nil
			}
		}
		select {
		case <-ctx.Done():
			return Device{}, ctx.Err()
		case <-time.After(c.poll):
		}
	}
	return Device{}, errors.New("AirVPN did not complete the device keys; look again in some minutes")
}

func (c *Client) RenameDevice(ctx context.Context, id, name string) error {
	return c.deviceAction(ctx, "modify", id, url.Values{"name": {name}})
}

func (c *Client) DeleteDevice(ctx context.Context, id string) error {
	return c.deviceAction(ctx, "delete", id, url.Values{})
}

// RenewDevice replaces the keys and the tunnel addresses of a device.
func (c *Client) RenewDevice(ctx context.Context, d Device) error {
	if err := c.deviceAction(ctx, "renew", d.ID, url.Values{}); err != nil {
		return err
	}
	_, err := c.waitDevice(ctx, d.ID, func(now Device) bool { return now.Renews > d.Renews })
	return err
}

func (c *Client) deviceAction(ctx context.Context, action, id string, params url.Values) error {
	if id == "" {
		return errors.New("no device id")
	}
	params.Set("action", action)
	params.Set("id", id)
	_, err := c.get(ctx, "devices", true, params)
	return err
}

// Generate returns the WireGuard configuration of a device. All servers use
// one key, so the server in the request has no effect on the result that we keep.
func (c *Client) Generate(ctx context.Context, dev Device, server string) (WGConfig, error) {
	body, err := c.get(ctx, "generator", true, url.Values{
		"system":        {"linux"},
		"servers":       {server},
		"protocols":     {"wireguard_1_udp_1637"},
		"device":        {dev.Name},
		"iplayer_entry": {"ipv4"},
		"iplayer_exit":  {"both"},
	})
	if err != nil {
		return WGConfig{}, err
	}
	cfg, err := ParseConfig(string(body))
	if err != nil {
		return WGConfig{}, err
	}
	// For an unknown device the API silently returns the Default device.
	for _, a := range cfg.Addresses {
		if strings.SplitN(a, "/", 2)[0] == dev.IPv4 {
			return cfg, nil
		}
	}
	return WGConfig{}, fmt.Errorf("AirVPN returned the keys of a different device, not %q", dev.Name)
}

// Disconnect ends the sessions of the account on one server and returns their
// number. The API also documents a device filter, but that ends no sessions.
//
// Do not change the parameter name without a test. The API ignores unknown
// parameters, and without a filter it ends every session of the account.
func (c *Client) Disconnect(ctx context.Context, server string) (ended int, err error) {
	if server == "" {
		return 0, errors.New("disconnect needs a server name")
	}
	var r struct {
		Ended int `json:"sessions_disconnected"`
	}
	err = c.getJSON(ctx, "disconnect", true, url.Values{"server": {server}}, &r)
	return r.Ended, err
}

type ExitInfo struct {
	IP     string `json:"ip"`
	AirVPN bool   `json:"airvpn"`
}

func (c *Client) WhatIsMyIP(ctx context.Context) (ExitInfo, error) {
	var r ExitInfo
	err := c.getJSON(ctx, whatIsMyIP, false, nil, &r)
	return r, err
}

// WGConfig is the part of a wg-quick file that applies to all servers.
type WGConfig struct {
	PrivateKey   string   `json:"private_key"`
	PresharedKey string   `json:"preshared_key"`
	PublicKey    string   `json:"public_key"`
	Addresses    []string `json:"addresses"`
	DNS          []string `json:"dns"`
}

// ParseConfig reads values from a wg-quick file. It never uses other
// directives, such as PostUp.
func ParseConfig(text string) (WGConfig, error) {
	var c WGConfig
	for line := range strings.Lines(text) {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "privatekey":
			c.PrivateKey = v
		case "presharedkey":
			c.PresharedKey = v
		case "publickey":
			c.PublicKey = v
		case "address":
			c.Addresses = splitList(v)
		case "dns":
			c.DNS = splitList(v)
		}
	}
	if c.PrivateKey == "" || c.PublicKey == "" || len(c.Addresses) == 0 || len(c.DNS) == 0 {
		return c, errors.New("the generated WireGuard config is not complete")
	}
	return c, nil
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// ValidPort tells if AirVPN supports WireGuard on this entry and port.
func ValidPort(entry, port int) bool {
	for _, p := range Ports(entry) {
		if p == port {
			return true
		}
	}
	return false
}

func Ports(entry int) []int {
	if entry == 3 {
		return []int{1637, 47107, 51820}
	}
	return []int{1637, 47107}
}

func FormatBandwidth(mbit int) string {
	if mbit >= 1000 {
		return strconv.FormatFloat(float64(mbit)/1000, 'f', -1, 64) + " Gbit/s"
	}
	return strconv.Itoa(mbit) + " Mbit/s"
}
