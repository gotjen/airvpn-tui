package ui

import (
	"context"
	"fmt"
	"unicode"

	tui "github.com/grindlemire/go-tui"

	"airvpn-tui/internal/api"
	"airvpn-tui/internal/elevate"
)

const pageSize = 10

// key handles one key. The order is: dialog, help, filter, panels.
func (m *model) key(k tui.KeyEvent) {
	switch {
	case k.Is(tui.KeyRune, tui.ModCtrl) && k.Rune == 'c':
		if m.dialog != nil {
			m.closeDialog(false)
		}
		m.quit()
	case m.dialog != nil:
		m.dialogKey(k)
	case m.help:
		m.help = false
	case m.filterOn:
		m.filterKey(k)
	default:
		m.panelKey(k)
	}
}

func (m *model) closeDialog(ok bool) {
	d := m.dialog
	m.dialog = nil // The callback can open a new dialog.
	value := string(d.value)
	clear(d.value)
	switch {
	case ok && d.submit != nil:
		d.submit(value)
	case !ok && d.cancel != nil:
		d.cancel()
	}
}

func (m *model) dialogKey(k tui.KeyEvent) {
	d := m.dialog
	switch {
	case k.Key == tui.KeyEscape:
		m.closeDialog(false)
	case k.Key == tui.KeyEnter:
		if !d.input || len(d.value) > 0 {
			m.closeDialog(true)
		}
	case d.input && k.Key == tui.KeyBackspace:
		if len(d.value) > 0 {
			d.value = d.value[:len(d.value)-1]
		}
	case d.input && k.Is(tui.KeyRune, tui.ModCtrl) && k.Rune == 'u':
		d.value = d.value[:0]
	case d.input:
		if r := k.Char(); k.IsRune() && !k.Mod.Has(tui.ModCtrl) && unicode.IsPrint(r) {
			d.value = append(d.value, r)
		}
	case k.Rune == 'y':
		m.closeDialog(true)
	case k.Rune == 'n', k.Rune == 'q':
		m.closeDialog(false)
	}
}

func (m *model) filterKey(k tui.KeyEvent) {
	switch {
	case k.Key == tui.KeyEscape:
		m.filterOn = false
		m.setFilter("")
	case k.Key == tui.KeyEnter:
		m.filterOn = false
	case k.Key == tui.KeyBackspace:
		if r := []rune(m.filter); len(r) > 0 {
			m.setFilter(string(r[:len(r)-1]))
		}
	case k.Key == tui.KeyDown:
		m.move(1)
	case k.Key == tui.KeyUp:
		m.move(-1)
	case k.IsRune() && !k.Mod.Has(tui.ModCtrl) && unicode.IsPrint(k.Char()):
		m.setFilter(m.filter + string(k.Char()))
	}
}

func (m *model) panelKey(k tui.KeyEvent) {
	m.message = "" // Show the key hints again.
	switch k.Key {
	case tui.KeyUp:
		m.move(-1)
	case tui.KeyDown:
		m.move(1)
	case tui.KeyPageUp:
		m.move(-pageSize)
	case tui.KeyPageDown:
		m.move(pageSize)
	case tui.KeyHome:
		m.cursor[m.focus] = 0
	case tui.KeyEnd:
		m.move(1 << 20)
	case tui.KeyLeft:
		m.setFocus(m.focus + panelCount - 1)
	case tui.KeyRight:
		m.setFocus(m.focus + 1)
	case tui.KeyTab:
		if k.Mod.Has(tui.ModShift) {
			m.setFocus(m.focus + panelCount - 1)
		} else {
			m.setFocus(m.focus + 1)
		}
	case tui.KeyEscape:
		m.setFilter("")
	case tui.KeyEnter:
		m.activate()
	case tui.KeyRune:
		if !k.Mod.Has(tui.ModCtrl) {
			m.runeKey(k.Char())
		}
	}
}

func (m *model) runeKey(r rune) {
	switch r {
	case 'q':
		m.quit()
	case '?':
		m.help = true
	case 'j':
		m.move(1)
	case 'k':
		m.move(-1)
	case 'g':
		m.cursor[m.focus] = 0
	case 'G':
		m.move(1 << 20)
	case 'h':
		m.setFocus(m.focus + panelCount - 1)
	case 'l':
		m.setFocus(m.focus + 1)
	case '1', '2', '3', '4', '5':
		m.setFocus(panel(r - '1'))
	case ' ':
		m.activate()
	case 'd':
		m.disconnect()
	case 'a':
		m.applyOptions()
	case '/':
		m.setFilter("")
		m.focus, m.filterOn = panelServers, true
	case 's':
		m.sortServers()
	case 'f':
		m.toggleFavorite()
	case 'r':
		m.refreshServers()
		m.refreshAccount()
		m.refreshSplit()
		m.refreshTailscale()
		m.refreshExit()
		m.info("Refreshing")
	case 'u':
		m.withRoot("Read the handshake", func(context.Context, *elevate.Helper) error { return nil }, func() {})
	}
}

func (m *model) setFocus(p panel) {
	m.focus = p % panelCount
	if m.focus == panelSplit {
		m.refreshSplit()
	}
}

func (m *model) sortServers() {
	m.changeSort()
	m.saveOptions()
	m.info("Sorted by %s", m.opts.Sort)
}

func (m *model) toggleFavorite() {
	s, ok := m.selectedServer()
	if m.focus != panelServers || !ok {
		return
	}
	m.keepRow(func() { m.opts.Favorites = toggled(m.opts.Favorites, s.Name) })
	m.saveOptions()
}

func (m *model) activate() {
	c := m.cursor[m.focus]
	switch m.focus {
	case panelServers:
		if r, ok := m.selectedRow(); ok && r.group {
			m.toggleGroup(r.key)
		} else if ok {
			m.connect(r.servers[0])
		}
	case panelSplit:
		if rows := m.splitRows(); c < len(rows) && rows[c].toggle != nil {
			rows[c].toggle()
			m.saveOptions()
		}
	case panelOptions:
		if rows := m.optionRows(); c < len(rows) {
			rows[c].change()
			m.saveOptions()
		}
	case panelAccount:
		if list := m.sessions(); c < len(list) {
			m.askEndSession(list[c])
		}
	}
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
				m.refreshAccount()
			})
	}}
}
