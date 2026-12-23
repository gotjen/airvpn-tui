package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"airvpn-tui/internal/api"
	"airvpn-tui/internal/elevate"
	"airvpn-tui/internal/store"
	"airvpn-tui/internal/tunnel"
)

const maxDeviceName = 32

// accountRow is a header, a device, or a session.
type accountRow struct {
	header  string
	device  *api.Device
	session *api.Session
}

func (m *model) accountRows() []accountRow {
	if m.account == nil {
		return nil
	}
	rows := []accountRow{{header: "Devices"}}
	for i := range m.devices {
		rows = append(rows, accountRow{device: &m.devices[i]})
	}
	rows = append(rows, accountRow{header: "Active sessions"})
	for i := range m.account.Sessions {
		rows = append(rows, accountRow{session: &m.account.Sessions[i]})
	}
	return rows
}

func (m *model) selectedAccount() accountRow {
	if rows := m.accountRows(); m.cursor[panelAccount] < len(rows) {
		return rows[m.cursor[panelAccount]]
	}
	return accountRow{}
}

func (m *model) ownDevice(d api.Device) bool { return d.Name == m.opts.Device }

func (m *model) accountKey(r rune) {
	row := m.selectedAccount()
	switch {
	case r == 'i':
		m.login()
	case r == 'o':
		m.askLogout()
	case !m.core.API.HasKey():
		m.info("Press i to log in first")
	case r == 'n':
		m.askAddDevice("")
	case r == 'x' && row.session != nil:
		m.askEndSession(*row.session)
	case row.device == nil:
		m.info("Select a device first")
	case !row.device.Ready():
		// AirVPN loses a change of a device that is not ready.
		m.info("Wait: the state of %s is %q. Press r to refresh.", row.device.Name, row.device.Status)
	case r == 'e':
		m.askRename(*row.device, "")
	case r == 'w':
		m.askRenew(*row.device)
	case r == 'x':
		m.askDelete(*row.device)
	}
}

func (m *model) login() {
	switch {
	case m.busy != "":
		m.info("Wait: %s", m.busy)
	case m.core.API.HasKey():
		m.info("Press o to log out first")
	default:
		m.askKey("")
	}
}

func (m *model) askLogout() {
	if !m.core.API.HasKey() {
		m.info("You are not logged in. Press i to log in.")
		return
	}
	text := []string{"This deletes the API key and the WireGuard keys from this PC. Your AirVPN account and its devices do not change.",
		"Exported .conf files stay in " + tunnel.ExportDir + ". They contain the private key. Delete them yourself."}
	if m.status.State != nil {
		text = append(text, "! This disconnects the VPN.")
	}
	if m.status.Boot {
		text = append(text, "! This stops the start at boot, because its file contains keys.")
	}
	m.dialog = &dialog{title: "Log out?", text: text, submit: func(string) { m.logout() }}
}

// logout first removes the tunnel and the start at boot, because they use the
// keys of the account. Only these steps need root.
func (m *model) logout() {
	state, boot := m.status.State, m.status.Boot
	if state == nil && !boot {
		m.deviceAction("Log out", func(context.Context) error { return m.core.Logout() }, func() { m.loggedOut(nil) })
		return
	}
	var releaseErr error
	m.withRoot("Log out", func(ctx context.Context, h *elevate.Helper) error {
		if boot {
			if err := h.Boot(nil); err != nil {
				return err
			}
		}
		if state != nil {
			if err := m.core.Disconnect(h); err != nil {
				return err
			}
			// This needs the API key. A failure must not prevent the logout.
			releaseErr = m.core.Release(ctx, state.Config.Device, state.Config.Server)
		}
		return m.core.Logout()
	}, func() { m.loggedOut(releaseErr) })
}

func (m *model) loggedOut(releaseErr error) {
	m.accountGen++
	m.account, m.devices = nil, nil
	m.clampCursors()
	m.info("Logged out")
	if releaseErr != nil {
		m.fail(fmt.Errorf("logged out, but AirVPN did not release the session: %w", releaseErr))
	}
	m.askKey("")
}

func (m *model) checkName(name string) error {
	if len(name) > maxDeviceName || strings.TrimSpace(name) != name {
		return fmt.Errorf("use 1 to %d characters, without a space at the start or end", maxDeviceName)
	}
	for _, r := range name {
		if r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_. ", r) {
			return fmt.Errorf("use letters, digits, space, dot, - and _")
		}
	}
	if slices.ContainsFunc(m.devices, func(d api.Device) bool { return strings.EqualFold(d.Name, name) }) {
		return fmt.Errorf("a device with this name exists")
	}
	return nil
}

// deviceAction runs one change of the account and then refreshes the list.
func (m *model) deviceAction(action string, work func(context.Context) error, done func()) {
	if m.busy != "" {
		m.info("Wait: %s", m.busy)
		return
	}
	m.busy = action
	background(m, func(ctx context.Context) (struct{}, error) { return struct{}{}, work(ctx) }, func(_ struct{}, err error) {
		m.busy = ""
		if err != nil {
			m.fail(err)
		} else {
			done()
		}
		m.refreshAccount(ignore)
	})
}

func (m *model) askAddDevice(problem string) {
	m.dialog = &dialog{title: "New device", text: problemText("Name of the device:", problem), input: true, submit: func(name string) {
		if err := m.checkName(name); err != nil {
			m.askAddDevice(err.Error())
			return
		}
		m.deviceAction("Add "+name, func(ctx context.Context) error {
			_, err := m.core.API.AddDevice(ctx, name)
			return err
		}, func() { m.info("Added %s", name) })
	}}
}

func (m *model) askRename(d api.Device, problem string) {
	m.dialog = &dialog{title: "Rename " + d.Name, text: problemText("New name of the device:", problem), input: true, submit: func(name string) {
		if err := m.checkName(name); err != nil {
			m.askRename(d, err.Error())
			return
		}
		m.deviceAction("Rename "+d.Name, func(ctx context.Context) error { return m.core.RenameDevice(ctx, d, name) }, func() {
			if m.ownDevice(d) {
				m.opts.Device = name
				m.saveOptions()
			}
			m.info("%s is now %s", d.Name, name)
		})
	}}
}

func problemText(text, problem string) []string {
	if problem == "" {
		return []string{text}
	}
	return []string{text, "! " + problem}
}

func (m *model) askRenew(d api.Device) {
	text := []string{fmt.Sprintf("%s gets new WireGuard keys and new tunnel addresses.", d.Name)}
	own := m.ownDevice(d)
	if own {
		text = append(text, "! This is the device of this PC. An active connection stops. This tool gets the new keys, but you must connect again.")
	} else {
		text = append(text, "! The old config of this device stops. Install a new config on it.")
	}
	m.dialog = &dialog{title: "Renew the keys?", text: text, submit: func(string) {
		if len(m.servers) == 0 {
			m.fail(fmt.Errorf("no server list; press r first"))
			return
		}
		server := m.servers[0].Name
		m.deviceAction("Renew "+d.Name, func(ctx context.Context) error { return m.core.RenewDevice(ctx, d, own, server) }, func() {
			m.info("%s has new keys", d.Name)
			if own && m.status.Up {
				m.info("%s has new keys. Disconnect, then connect again.", d.Name)
			}
		})
	}}
}

func (m *model) askDelete(d api.Device) {
	text := []string{fmt.Sprintf("This deletes %s and its keys from your AirVPN account.", d.Name)}
	if m.ownDevice(d) {
		text = append(text, "! This is the device of this PC. An active connection stops. The next connection makes a new device.")
	} else {
		text = append(text, "! The device cannot connect after this.")
	}
	own := m.ownDevice(d)
	m.dialog = &dialog{title: "Delete the device?", text: text, submit: func(string) {
		m.deviceAction("Delete "+d.Name, func(ctx context.Context) error {
			if err := m.core.API.DeleteDevice(ctx, d.ID); err != nil || !own {
				return err
			}
			return m.core.Store.SetDeviceKeys(store.DeviceKeys{}) // The old keys do not operate.
		}, func() { m.info("Deleted %s", d.Name) })
	}}
}

func (m *model) accountLine(r accountRow) line {
	switch {
	case r.device != nil:
		l := line{span(plain, "  "+pad(r.device.Name, 16))}
		if m.ownDevice(*r.device) {
			l = append(l, span(green, " this PC"))
		} else if !r.device.Ready() {
			l = append(l, span(yellow, " "+r.device.Status))
		}
		return l
	case r.session != nil:
		return line{span(plain, "  "+pad(r.session.Device, 14)+" "), span(cyan, r.session.Server)}
	}
	return text(cyan, "%s", r.header)
}

func (m *model) accountDetail() []line {
	if !m.core.API.HasKey() {
		return []line{text(plain, "Not logged in"), nil, text(dim, "i logs in with an API key"), field("Get a key", plain, "%s", apiKeyPage)}
	}
	if m.account == nil {
		return []line{text(dim, "No data. Press r to try again."), nil, text(dim, "o logs out")}
	}
	days := green
	if m.account.DaysLeft <= expiryDays {
		days = yellow
	}
	out := []line{
		field("Login", plain, "%s", m.account.Login),
		field("Subscription", days, "%d days remain", m.account.DaysLeft),
		field("Devices", plain, "%d", len(m.devices)),
		field("Sessions", plain, "%d", len(m.account.Sessions)),
		field("Key store", plain, "%s", m.core.Store.Backend()),
		text(dim, "o logs out and deletes the keys from this PC"),
		nil,
	}
	switch r := m.selectedAccount(); {
	case r.device != nil:
		return append(out, deviceDetail(*r.device)...)
	case r.session != nil:
		return append(out, m.sessionDetail(*r.session)...)
	}
	return append(out, text(dim, "n makes a new device"))
}

func deviceDetail(d api.Device) []line {
	state := green
	if !d.Ready() {
		state = yellow
	}
	return []line{
		text(bold, "%s", d.Name),
		field("State", state, "%s", d.Status),
		field("Tunnel IP", plain, "%s", d.IPv4),
		field("", plain, "%s", d.IPv6),
		field("Renewals", plain, "%d", d.Renews),
		nil,
		text(dim, "e rename   w renew the keys   x delete   n new device"),
	}
}

func (m *model) sessionDetail(s api.Session) []line {
	out := []line{
		text(bold, "%s on %s", s.Device, s.Server),
		field("Location", plain, "%s, %s", s.Location, s.Country),
		field("Uptime", plain, "%s", duration(time.Since(time.Unix(s.Since, 0)))),
		field("Traffic", plain, "↓ %s  ↑ %s", size(s.Write), size(s.Read)),
		field("Speed", plain, "↓ %s  ↑ %s", rate(float64(s.SpeedWrite)), rate(float64(s.SpeedRead))),
		field("Exit IP", plain, "%s", s.ExitV4),
		field("", plain, "%s", s.ExitV6),
	}
	if srv, ok := m.server(s.Server); ok {
		style := green
		if srv.Health != "ok" {
			style = red
		}
		out = append(out, field("Server", style, "%s, load %d%% %s", srv.Health, srv.Load, srv.Warning))
	}
	return append(out, nil, text(dim, "x ends the session"))
}

func (m *model) askEndSession(s api.Session) {
	text := []string{fmt.Sprintf("This ends the AirVPN session of %q on %s.", s.Device, s.Server)}
	if api.SharedServer(m.sessions(), s.Device, s.Server) {
		text = append(text, "! Other devices use this server. Their sessions end too.")
	}
	if m.status.Up && m.status.State.Config.Server == s.Server {
		text = append(text, "! This PC uses this server. Use d to disconnect it.")
	}
	m.dialog = &dialog{title: "End the session?", text: text, submit: func(string) {
		background(m, func(ctx context.Context) (int, error) { return m.core.API.Disconnect(ctx, s.Server) },
			func(ended int, err error) {
				if err != nil {
					m.fail(err)
					return
				}
				m.info("AirVPN ended %d sessions on %s. The list changes later.", ended, s.Server)
				m.refreshAccount(m.report)
			})
	}}
}
