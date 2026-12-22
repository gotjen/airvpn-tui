// Package ui is the terminal interface. It is the only package that uses go-tui.
package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"airvpn-tui/internal/api"
	"airvpn-tui/internal/core"
	"airvpn-tui/internal/elevate"
	"airvpn-tui/internal/split"
	"airvpn-tui/internal/store"
	"airvpn-tui/internal/tunnel"
)

type panel int

const (
	panelStatus panel = iota
	panelServers
	panelSplit
	panelOptions
	panelAccount
	panelCount
)

var panelNames = [panelCount]string{"Status", "Servers", "Split tunnel", "Options", "Account"}

const (
	statusEvery  = time.Second
	serversEvery = 2 * time.Minute
	accountEvery = time.Minute
	oldHandshake = 3 * time.Minute // WireGuard makes a new one after 2 minutes.
	expiryDays   = 14
	apiKeyPage   = "https://airvpn.org/apisettings/"
)

var sortModes = []string{"name", "load", "users"}

// dialog is a floating pane. It takes all keys while it is open.
type dialog struct {
	title  string
	text   []string
	input  bool // Has a field.
	masked bool // Hides the text.
	value  []rune
	submit func(value string) // For input: Enter. Else: y or Enter.
	cancel func()
}

// model is the state of the interface. Only the main loop changes it.
type model struct {
	core  *core.Core
	opts  store.Options
	queue func(func()) // Runs a function on the main loop.
	quit  func()

	focus    panel
	cursor   [panelCount]int
	servers  []api.Server
	licenses string // The license texts of the program and its dependencies.
	scrolls  int    // How far the connection pane can scroll. The Status cursor is its position.
	filter   string
	filterOn bool            // The filter line gets the keys.
	toggled  map[string]bool // Groups that differ from the default.

	status     tunnel.Status
	statusErr  string
	downRate   float64
	upRate     float64
	lastRead   time.Time
	exit       api.ExitInfo
	exitGen    int // Drops an answer from before a route change.
	account    *api.UserInfo
	accountGen int // Drops an answer from before a logout.
	devices    []api.Device
	tailscale  tunnel.Tailscale

	services   []string
	apps       []split.App
	chosenApps []split.App
	appsErr    error
	servErr    error

	helper  *elevate.Helper
	busy    string // The action that runs now.
	message string
	refresh int   // Parts of the refresh that still run.
	problem error // The first error of the refresh.
	keepTor bool  // The user refused the normal address.
	isError bool
	dialog  *dialog
	help    bool
}

func newModel(c *core.Core, o store.Options) *model {
	m := &model{core: c, opts: o, queue: func(f func()) { f() }, quit: func() {}, focus: panelServers, toggled: map[string]bool{}}
	if !slices.Contains(sortModes, m.opts.Sort) {
		m.opts.Sort = sortModes[0]
	}
	m.servers = c.Store.CachedServers()
	m.appsErr, m.servErr = split.AppsSupported(), split.ServicesSupported()
	return m
}

func (m *model) info(format string, a ...any) {
	m.message, m.isError = fmt.Sprintf(format, a...), false
}
func (m *model) fail(err error) {
	m.message, m.isError = err.Error(), true
	if errors.Is(err, api.ErrOnion) && m.dialog == nil && !m.keepTor {
		m.askNormalAddress()
	}
}

func (m *model) askNormalAddress() {
	m.dialog = &dialog{
		title: "Use airvpn.org?",
		text: []string{"The onion address of AirVPN does not answer.",
			"Until you close the program, requests can go to airvpn.org without Tor."},
		submit: func(string) {
			m.core.API.UseOnion("")
			if !m.core.API.HasKey() {
				m.loadKey()
			}
			m.refreshAll()
		},
		cancel: func() { m.keepTor = true },
	}
}

// refreshAll reports when all parts are complete.
func (m *model) refreshAll() {
	if m.refresh > 0 {
		m.info("Refreshing")
		return
	}
	m.refresh, m.problem = 3, nil
	m.info("Refreshing")
	m.refreshServers(m.refreshed)
	m.refreshAccount(m.refreshed)
	m.refreshExit(m.refreshed)
	m.refreshSplit()
	m.refreshTailscale()
}

func (m *model) refreshed(err error) {
	if m.problem == nil {
		m.problem = err
	}
	if m.refresh--; m.refresh > 0 {
		return
	}
	if m.problem != nil {
		m.fail(m.problem)
	} else if m.busy == "" {
		m.info("Refreshed at %s", time.Now().Format("15:04:05"))
	}
}

// ignore is for refreshes by the timer. They show no error, because the next
// one follows soon, and the old data stay on the screen.
func ignore(error) {}

// background runs work outside the main loop, then done on the main loop.
func background[T any](m *model, work func(context.Context) (T, error), done func(T, error)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		v, err := work(ctx)
		m.queue(func() { done(v, err) })
	}()
}

// --- data ---

func (m *model) refreshStatus() {
	h := m.helper
	if m.busy != "" {
		h = nil // The helper is in use. The data without root is sufficient.
	}
	background(m, func(context.Context) (tunnel.Status, error) {
		if h != nil {
			return h.Status()
		}
		return tunnel.ReadStatus()
	}, m.gotStatus)
}

func (m *model) gotStatus(s tunnel.Status, err error) {
	if err != nil {
		m.statusErr = err.Error()
		return
	}
	m.statusErr = ""
	now := time.Now()
	if dt := now.Sub(m.lastRead).Seconds(); s.Up && m.status.Up && dt > 0 && s.RX >= m.status.RX && s.TX >= m.status.TX {
		m.downRate, m.upRate = float64(s.RX-m.status.RX)/dt, float64(s.TX-m.status.TX)/dt
	} else {
		m.downRate, m.upRate = 0, 0
	}
	if s.Handshake.IsZero() && s.Up {
		s.Handshake = m.status.Handshake
	}
	if s.Up && !m.status.Up && m.busy == "" {
		m.refreshExit(ignore)
	}
	if s.State != nil && m.chosenApps == nil {
		m.chosenApps = s.State.Config.Apps
	}
	m.status, m.lastRead = s, now
}

func (m *model) refreshServers(done func(error)) {
	background(m, m.core.Servers, func(list []api.Server, err error) {
		if list != nil {
			m.keepRow(func() { m.servers = list })
		}
		done(err)
	})
}

func (m *model) refreshExit(done func(error)) {
	m.exitGen++
	gen := m.exitGen
	background(m, m.core.API.WhatIsMyIP, func(e api.ExitInfo, err error) {
		if err == nil && gen == m.exitGen {
			m.exit = e
		}
		done(err)
	})
}

type accountData struct {
	user    api.UserInfo
	devices []api.Device
}

func (m *model) refreshAccount(done func(error)) {
	if !m.core.API.HasKey() {
		done(nil)
		return
	}
	gen := m.accountGen
	background(m, func(ctx context.Context) (accountData, error) {
		u, err := m.core.API.UserInfo(ctx)
		if err != nil {
			return accountData{}, err
		}
		d, err := m.core.API.Devices(ctx)
		return accountData{u, d}, err
	}, func(d accountData, err error) {
		if gen != m.accountGen {
			done(nil)
			return
		}
		done(err)
		if err != nil {
			return
		}
		m.account, m.devices = &d.user, d.devices
		m.clampCursors()
	})
}

func (m *model) refreshTailscale() {
	background(m, func(context.Context) (tunnel.Tailscale, error) { return tunnel.ReadTailscale(), nil },
		func(t tunnel.Tailscale, _ error) { m.tailscale = t })
}

func (m *model) refreshSplit() {
	type lists struct {
		services []string
		apps     []split.App
	}
	servErr, appsErr := m.servErr, m.appsErr
	background(m, func(context.Context) (l lists, err error) {
		if appsErr == nil {
			l.apps = split.Apps(userID())
		}
		if servErr == nil {
			l.services, err = split.Services()
		}
		return l, err
	}, func(l lists, err error) {
		m.services, m.apps = l.services, l.apps
		if err != nil {
			m.fail(err)
		}
		m.clampCursors()
	})
}

// --- key and root access ---

func (m *model) loadKey() {
	background(m, func(context.Context) (struct{}, error) { return struct{}{}, m.core.LoadKey() }, func(_ struct{}, err error) {
		switch {
		case err == core.ErrNoKey:
			m.askKey("")
		case err != nil:
			m.fail(err)
		default:
			m.refreshAccount(m.report)
		}
	})
}

func (m *model) askKey(problem string) {
	text := []string{"Get your API key: " + apiKeyPage, "Store: " + m.core.Store.Backend()}
	if problem != "" {
		text = append(text, "! "+problem)
	}
	m.dialog = &dialog{title: "AirVPN API key", text: text, input: true, masked: true, submit: func(key string) {
		if m.busy != "" {
			m.info("Wait: %s", m.busy)
			return
		}
		m.busy = "Test the API key"
		background(m, func(ctx context.Context) (struct{}, error) { return struct{}{}, m.core.SetKey(ctx, key) },
			func(_ struct{}, err error) {
				m.busy = ""
				if err != nil {
					m.askKey(err.Error())
					return
				}
				m.info("The key is in: %s", m.core.Store.Backend())
				m.refreshAccount(m.report)
			})
	}}
}

// withRoot runs work with the root helper. It asks for the password if there
// is no helper yet. Only one action runs at a time.
func (m *model) withRoot(action string, work func(context.Context, *elevate.Helper) error, done func()) {
	if m.busy != "" {
		m.info("Wait: %s", m.busy)
		return
	}
	m.busy, m.message = action, ""
	h := m.helper
	type result struct{ h *elevate.Helper }
	background(m, func(ctx context.Context) (result, error) {
		if h == nil {
			var err error
			if h, err = elevate.StartWithPrompt(m.askPassword(action)); err != nil {
				return result{}, err
			}
		}
		// The password can take a long time, so start a new time limit.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		return result{h}, work(wctx, h)
	}, func(r result, err error) {
		m.busy = ""
		if r.h != nil {
			m.helper = r.h
		}
		switch {
		case err == elevate.ErrCancelled:
			m.info("Cancelled. Nothing changed.")
		case err != nil:
			if strings.Contains(err.Error(), "the root helper stopped") {
				m.helper = nil
			}
			m.fail(err)
		default:
			done()
		}
		m.exit = api.ExitInfo{}
		m.refreshStatus()
		m.refreshExit(ignore)
	})
}

// askPassword runs outside the main loop and waits for the dialog.
func (m *model) askPassword(action string) elevate.Ask {
	return func(retry bool) ([]byte, bool) {
		answer := make(chan []byte, 1)
		m.queue(func() {
			text := []string{action + " needs root permission."}
			if retry {
				text = append(text, "! Wrong password. Try again.")
			}
			m.dialog = &dialog{title: "Password", text: text, input: true, masked: true,
				submit: func(v string) { answer <- []byte(v) },
				cancel: func() { close(answer) },
			}
		})
		p, ok := <-answer
		return p, ok
	}
}

// --- actions ---

func (m *model) connect(s api.Server) {
	if s.Health == "error" {
		m.fail(fmt.Errorf("AirVPN reports an error on %s: %s", s.Name, s.Warning))
		return
	}
	o, apps := m.opts, slices.Clone(m.chosenApps)
	var old tunnel.Config
	if m.status.Up {
		old = m.status.State.Config
	}
	m.withRoot("Connect to "+s.Name, func(ctx context.Context, h *elevate.Helper) error {
		return m.core.Connect(ctx, h, o, s, apps)
	}, func() {
		m.opts.LastServer = s.Name
		m.saveOptions()
		m.info("Connected to %s", s.Name)
		if old.Server != "" && old.Server != s.Name {
			m.release(old, func(error) {}) // Else, the old session stays for some minutes.
		}
	})
}

func (m *model) disconnect() {
	if m.status.State == nil {
		m.info("The VPN is off")
		return
	}
	c := m.status.State.Config
	m.withRoot("Disconnect", func(_ context.Context, h *elevate.Helper) error { return m.core.Disconnect(h) }, func() {
		m.info("The VPN is off")
		m.release(c, func(err error) {
			if err != nil {
				m.fail(fmt.Errorf("the VPN is off, but AirVPN did not release the session: %w", err))
			}
		})
	})
}

func (m *model) release(c tunnel.Config, done func(error)) {
	background(m, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, m.core.Release(ctx, c.Device, c.Server)
	},
		func(_ struct{}, err error) {
			done(err)
			m.refreshAccount(ignore)
		})
}

// report shows an error, but not during an action.
func (m *model) report(err error) {
	if err != nil && m.busy == "" {
		m.fail(err)
	}
}

func (m *model) toggleBoot() {
	if m.status.Boot {
		m.withRoot("Stop the start at boot", func(_ context.Context, h *elevate.Helper) error { return h.Boot(nil) },
			func() { m.info("The VPN does not start at boot") })
		return
	}
	s, ok := m.activeServer()
	if !ok {
		s, ok = m.server(m.opts.LastServer)
	}
	if !ok {
		m.info("Connect to a server first")
		return
	}
	o := m.opts
	m.withRoot("Start at boot", func(ctx context.Context, h *elevate.Helper) error { return m.core.EnableBoot(ctx, h, o, s) },
		func() { m.info("The VPN starts at boot, with %s until you use a different server", s.Name) })
}

func (m *model) saveOptions() {
	if err := m.core.Store.SetOptions(m.opts); err != nil {
		m.fail(err)
	}
}

// changed is true if the active connection uses other options.
func (m *model) changed() bool {
	if !m.status.Up {
		return false
	}
	s, ok := m.activeServer()
	if !ok {
		return false
	}
	c, o := m.status.State.Config, m.opts
	want := core.Spec(store.DeviceKeys{Device: c.Device, Config: api.WGConfig{Addresses: c.Addresses}}, o, s, m.chosenApps).Config
	return want.Endpoint != c.Endpoint || o.MTU != c.MTU || o.Keepalive != c.Keepalive ||
		o.KillSwitch != c.KillSwitch || o.ExitDirect != c.ExitDirect || o.SplitMode != c.SplitMode ||
		o.ExitIPv4Only && len(c.Addresses) > 1 ||
		!slices.Equal(o.SplitServices, c.Services) || o.SplitMode != split.Off && !slices.Equal(m.chosenApps, c.Apps)
}

func (m *model) applyOptions() {
	if !m.status.Up {
		m.info("The options apply to the next connection")
		return
	}
	if s, ok := m.activeServer(); ok {
		m.connect(s)
	}
}

func (m *model) activeServer() (api.Server, bool) {
	if !m.status.Up {
		return api.Server{}, false
	}
	return m.server(m.status.State.Config.Server)
}

func (m *model) server(name string) (api.Server, bool) {
	for _, s := range m.servers {
		if s.Name == name {
			return s, true
		}
	}
	return api.Server{}, false
}

// --- lists ---

func (m *model) favorite(name string) bool { return slices.Contains(m.opts.Favorites, name) }

type splitRow struct {
	label   string
	header  bool
	checked bool
	toggle  func()
}

func toggled[T comparable](list []T, v T) []T {
	if i := slices.Index(list, v); i >= 0 {
		return slices.Delete(slices.Clone(list), i, i+1)
	}
	return append(slices.Clone(list), v)
}

func (m *model) splitRows() []splitRow {
	mode := m.opts.SplitMode
	rows := []splitRow{{label: "Mode: " + mode, toggle: func() {
		m.opts.SplitMode = next([]string{split.Off, split.Exclude, split.Include}, mode)
	}}}
	if m.appsErr != nil {
		return []splitRow{{label: m.appsErr.Error(), header: true}}
	}
	rows = append(rows, splitRow{label: "Apps", header: true})
	for _, a := range m.apps {
		rows = append(rows, splitRow{label: a.Label, checked: slices.Contains(m.chosenApps, a), toggle: func() {
			m.chosenApps = toggled(m.chosenApps, a)
		}})
	}
	rows = append(rows, splitRow{label: "Services", header: true})
	if m.servErr != nil {
		return append(rows, splitRow{label: m.servErr.Error(), header: true})
	}
	names := slices.Clone(m.services)
	for _, s := range m.opts.SplitServices { // Selected, but not running now.
		if !slices.Contains(names, s) {
			names = append(names, s)
		}
	}
	for _, s := range names {
		rows = append(rows, splitRow{label: strings.TrimSuffix(s, ".service"), checked: slices.Contains(m.opts.SplitServices, s), toggle: func() {
			m.opts.SplitServices = toggled(m.opts.SplitServices, s)
		}})
	}
	return rows
}

func next[T comparable](list []T, v T) T {
	return list[(slices.Index(list, v)+1)%len(list)]
}

type optionRow struct {
	label, value, help string
	change             func()
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func (m *model) optionRows() []optionRow {
	o := &m.opts
	ipv := map[bool]string{false: "IPv4", true: "IPv6"}
	exit := map[bool]string{false: "IPv4 + IPv6", true: "IPv4 only"}
	exitNode := map[bool]string{false: "VPN", true: "direct"}
	return []optionRow{
		{"Kill switch", onOff(o.KillSwitch), "Blocks traffic outside the tunnel, except LAN, DHCP and Tailscale transport. Disconnect or a restart of the PC removes it.",
			func() { o.KillSwitch = !o.KillSwitch }},
		{"Port", fmt.Sprint(o.Port), "UDP port of the server. Change it if a network blocks the connection.",
			func() { o.Port = next(api.Ports(o.Entry), o.Port) }},
		{"Entry", fmt.Sprint(o.Entry), "Entry address of the server. Entry 3 has the additional port 51820.", func() {
			o.Entry = next([]int{1, 3}, o.Entry)
			if !api.ValidPort(o.Entry, o.Port) {
				o.Port = api.Ports(o.Entry)[0]
			}
		}},
		{"Connect with", ipv[o.EntryIPv6], "IP version between this PC and the server.", func() { o.EntryIPv6 = !o.EntryIPv6 }},
		{"Tunnel carries", exit[o.ExitIPv4Only], "With IPv4 only, IPv6 to the internet is blocked while connected.", func() { o.ExitIPv4Only = !o.ExitIPv4Only }},
		{"MTU", fmt.Sprint(o.MTU), "Packet size in the tunnel. Decrease it if some pages do not load.",
			func() { o.MTU = next([]int{1280, 1320, 1380, 1420}, o.MTU) }},
		{"Keepalive", fmt.Sprintf("%d s", o.Keepalive), "Interval of the packets that keep the connection open through NAT.",
			func() { o.Keepalive = next([]int{15, 25, 60, 0}, o.Keepalive) }},
		{"Exit node traffic", exitNode[o.ExitDirect], "Path of traffic from other tailnet devices that use this PC as an exit node. With the kill switch on, it always uses the VPN.",
			func() { o.ExitDirect = !o.ExitDirect }},
		{"Start at boot", onOff(m.status.Boot), "A systemd service starts the last connection at boot. The keys are then also in " + tunnel.BootFile + ", which only root can read. The kill switch starts together with the connection, not before it.",
			m.toggleBoot},
		{"API address", m.apiAddress(), "auto uses the onion address of AirVPN if Tor operates on this PC. This is slower. The check of the exit IP always goes direct, and does not contain your key.", func() {
			o.NoOnion = !o.NoOnion
			m.core.SelectAddress(*o)
			m.keepTor = false
		}},
		{"DNS blocklists", "website", "AirVPN filters DNS on its servers. The API has no function for this setting. Change it on airvpn.org: Client Area, DNS.", func() {}},
	}
}

func (m *model) apiAddress() string {
	switch {
	case m.opts.NoOnion:
		return "airvpn.org"
	case m.core.API.OnionInUse():
		return "auto (Tor)"
	}
	return "auto"
}

func (m *model) sessions() []api.Session {
	if m.account == nil {
		return nil
	}
	return m.account.Sessions
}

func (m *model) rows(p panel) int {
	switch p {
	case panelStatus:
		return m.scrolls + 1
	case panelServers:
		return len(m.serverRows())
	case panelSplit:
		return len(m.splitRows())
	case panelOptions:
		return len(m.optionRows())
	case panelAccount:
		return len(m.accountRows())
	}
	return 0
}

func (m *model) clampCursors() {
	for p := range panelCount {
		m.cursor[p] = max(0, min(m.cursor[p], m.rows(p)-1))
	}
}

func (m *model) move(delta int) {
	m.cursor[m.focus] += delta
	m.clampCursors()
}

func (m *model) warnings() []string {
	var w []string
	if m.statusErr != "" {
		w = append(w, m.statusErr)
	}
	if m.status.Stale {
		w = append(w, "The VPN stopped without a cleanup. Press d to restore the network settings.")
	}
	if m.status.Up {
		w = append(w, m.status.State.Warnings...)
		if t := m.status.Handshake; m.helper != nil && !t.IsZero() && time.Since(t) > oldHandshake {
			w = append(w, "No handshake for "+duration(time.Since(t))+". The server possibly does not answer.")
		}
		if s, ok := m.activeServer(); ok && s.Health != "ok" {
			w = append(w, strings.TrimSpace(fmt.Sprintf("Server health: %s. %s", s.Health, s.Warning)))
		}
		if m.changed() {
			w = append(w, "The options changed. Press a to apply them.")
		}
	}
	if m.account != nil && m.account.DaysLeft <= expiryDays {
		w = append(w, fmt.Sprintf("The subscription ends in %d days.", m.account.DaysLeft))
	}
	return w
}

func duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
}

func size(n uint64) string {
	f, units := float64(n), []string{"B", "kB", "MB", "GB", "TB"}
	i := 0
	for ; f >= 1000 && i < len(units)-1; i++ {
		f /= 1000
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

func rate(bytes float64) string {
	bits := bytes * 8
	switch {
	case bits >= 1e6:
		return fmt.Sprintf("%.1f Mb/s", bits/1e6)
	case bits >= 1e3:
		return fmt.Sprintf("%.0f kb/s", bits/1e3)
	}
	return fmt.Sprintf("%.0f b/s", bits)
}
