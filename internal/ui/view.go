package ui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tui "github.com/grindlemire/go-tui"

	"airvpn-tui/internal/api"
	"airvpn-tui/internal/tunnel"
)

const (
	statusHeight    = 5
	collapsedHeight = 3
	minLeftWidth    = 32
	narrow          = 72 // Below this width, there is no detail pane.
	dialogWidth     = 64
	loadWidth       = 5
	fullLine        = 60 // A line of a license text that is this long is not the end of a paragraph.
	maskRune        = "•"
)

// Only the 16 terminal colors, so that the theme of the user applies.
var (
	plain  = tui.NewStyle()
	bold   = plain.Bold()
	dim    = subtle()
	green  = color(tui.Green)
	yellow = color(tui.Yellow)
	red    = color(tui.Red)
	blue   = color(tui.Blue)
	cyan   = color(tui.Cyan)
)

func color(c tui.Color) tui.Style {
	if os.Getenv("NO_COLOR") != "" {
		return tui.NewStyle()
	}
	return tui.NewStyle().Foreground(c)
}

// subtle is bright black, because some terminals show the dim attribute as normal text.
func subtle() tui.Style {
	if os.Getenv("NO_COLOR") != "" {
		return tui.NewStyle().Dim()
	}
	return color(tui.BrightBlack)
}

// flex sets a direction. Without DisplayFlex, go-tui ignores the direction.
func flex(d tui.Direction) tui.Option {
	return func(e *tui.Element) { e.Apply(tui.WithDisplay(tui.DisplayFlex), tui.WithDirection(d)) }
}

type line []tui.TextSpan

func span(s tui.Style, text string) tui.TextSpan { return tui.TextSpan{Text: text, Style: s} }

func text(s tui.Style, format string, a ...any) line { return line{span(s, fmt.Sprintf(format, a...))} }

// element makes one row. A selected row is reversed, so that the selection
// is also visible without color.
func (l line) element(width int, selected bool) *tui.Element {
	used := 0
	out := make([]tui.TextSpan, 0, len(l)+1)
	for _, s := range l {
		if rest := width - used; tui.StringWidth(s.Text) > rest {
			s.Text = cut(s.Text, rest)
		}
		used += tui.StringWidth(s.Text)
		if selected {
			s.Style = s.Style.Reverse()
		}
		out = append(out, s)
	}
	if selected && used < width {
		out = append(out, span(plain.Reverse(), strings.Repeat(" ", width-used)))
	}
	return tui.New(tui.WithRichText(out...), tui.WithHeight(1), tui.WithWidth(width), tui.WithWrap(false), tui.WithFlexShrink(0))
}

func cut(s string, width int) string {
	if tui.StringWidth(s) <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	var b strings.Builder
	used := 0
	for len(s) > 0 {
		c, w, n := tui.NextCluster(s)
		if used+w > width-1 {
			break
		}
		b.WriteString(c)
		used += w
		s = s[n:]
	}
	return b.String() + "…"
}

func pad(s string, width int) string {
	s = cut(s, width)
	return s + strings.Repeat(" ", max(0, width-tui.StringWidth(s)))
}

func wrap(s string, width int) []string {
	var lines []string
	cur := ""
	for _, w := range strings.Fields(s) {
		if cur != "" && tui.StringWidth(cur)+1+tui.StringWidth(w) > width {
			lines = append(lines, cur)
			cur = ""
		}
		if cur != "" {
			cur += " "
		}
		cur += w
	}
	return append(lines, cur)
}

// area is the position of a panel, for the mouse.
type area struct{ x, y, w, h, first int }

func (a area) has(x, y int) bool { return x >= a.x && x < a.x+a.w && y >= a.y && y < a.y+a.h }

type view struct {
	m      *model
	app    *tui.App
	areas  [panelCount]area
	detail area // The pane on the right. It scrolls with the Status panel.
}

func (v *view) KeyMap() tui.KeyMap {
	return tui.KeyMap{tui.On(tui.AnyKey, func(k tui.KeyEvent) { v.m.key(k); v.app.MarkDirty() })}
}

func (v *view) HandleMouse(e tui.MouseEvent) bool {
	m := v.m
	if m.dialog != nil || m.help || e.Action != tui.MousePress {
		return false
	}
	if m.focus == panelStatus && (v.detail.has(e.X, e.Y) || v.areas[panelStatus].has(e.X, e.Y)) {
		switch e.Button {
		case tui.MouseWheelUp:
			m.move(-3)
		case tui.MouseWheelDown:
			m.move(3)
		default:
			return false
		}
		v.app.MarkDirty()
		return true
	}
	for p, a := range v.areas {
		if !a.has(e.X, e.Y) {
			continue
		}
		switch e.Button {
		case tui.MouseWheelUp:
			m.cursor[p] -= 3
		case tui.MouseWheelDown:
			m.cursor[p] += 3
		case tui.MouseLeft:
			if row := e.Y - a.y - 1; panel(p) == m.focus && row >= 0 && row < a.h-2 {
				m.cursor[p] = a.first + row
				if r, ok := m.selectedRow(); panel(p) == panelServers && ok && r.group && a.first+row == m.cursor[p] {
					m.toggleGroup(r.key)
				}
			} else {
				m.setFocus(panel(p))
			}
		default:
			return false
		}
		m.clampCursors()
		v.app.MarkDirty()
		return true
	}
	return false
}

func (v *view) Render(app *tui.App) *tui.Element {
	w, h := app.Size()
	root := v.layout(w, h)
	switch {
	case v.m.dialog != nil:
		d := v.m.dialog
		root.AddChild(v.overlay(app, d.title, d.lines(min(dialogWidth, w)-4), w, h))
	case v.m.help:
		root.AddChild(v.overlay(app, "Keys", helpLines(), w, h))
	}
	return root
}

// layout makes everything below the floating pane.
func (v *view) layout(w, h int) *tui.Element {
	root := tui.New(tui.WithSize(w, h), flex(tui.Column))
	body := tui.New(tui.WithSize(w, max(0, h-1)), flex(tui.Row))
	left := w
	v.detail, v.m.scrolls = area{}, 0
	if w >= narrow {
		left = max(minLeftWidth, w/3)
	}
	body.AddChild(v.panels(left, h-1))
	if w >= narrow {
		title, lines := v.m.detail(w - left - 4)
		first := 0
		if v.m.focus == panelStatus {
			v.m.scrolls = max(0, len(lines)-(h-3))
			v.m.clampCursors()
			first = v.m.cursor[panelStatus]
		}
		v.detail = area{x: left, w: w - left, h: h - 1}
		body.AddChild(box(title, lines, w-left, h-1, false, -1, first))
	}
	root.AddChild(body, v.m.footer(w))
	return root
}

// overlay floats over the panels.
func (v *view) overlay(app *tui.App, title string, lines []line, w, h int) *tui.Element {
	open := tui.NewState(true)
	open.BindApp(app)
	m := tui.NewModal(tui.WithModalOpen(open), tui.WithModalBackdrop("none"), tui.WithModalTrapFocus(false),
		tui.WithModalElementOptions(tui.WithSize(w, h), flex(tui.Column), tui.WithJustify(tui.JustifyCenter), tui.WithAlign(tui.AlignCenter)))
	el := m.Render(app)
	pane := box(title, lines, min(dialogWidth, w), min(len(lines)+2, h), true, -1, 0)
	pane.Apply(tui.WithBackground(plain))
	el.AddChild(pane)
	return el
}

func (v *view) panels(w, h int) *tui.Element {
	m := v.m
	heights := [panelCount]int{statusHeight, collapsedHeight, collapsedHeight, collapsedHeight, collapsedHeight}
	big := m.focus
	if big == panelStatus {
		big = panelServers
	}
	used := 0
	for _, x := range heights {
		used += x
	}
	heights[big] += max(0, h-used)
	col := tui.New(tui.WithSize(w, h), flex(tui.Column))
	y := 0
	for p := range panelCount {
		inner := heights[p] - 2
		lines, title := m.panelLines(p, w-4), fmt.Sprintf("[%d]─%s", p+1, panelNames[p])
		selected, first := -1, 0
		if p == panelServers {
			title += "─" + m.opts.Sort
			if m.filterOn || m.filter != "" {
				title += "─/" + m.filter
			}
		}
		if p == big && p != panelStatus {
			if m.focus == p {
				selected = m.cursor[p]
			}
			// Keep the cursor in the middle, if the list is long.
			first = max(0, min(m.cursor[p]-inner/2, len(lines)-inner))
		} else if p == panelServers {
			first = max(0, min(m.cursor[p], len(lines)-inner))
		}
		v.areas[p] = area{0, y, w, heights[p], first}
		y += heights[p]
		col.AddChild(box(title, lines, w, heights[p], m.focus == p, selected, first))
	}
	return col
}

func box(title string, lines []line, w, h int, active bool, selected, first int) *tui.Element {
	style := plain
	if active {
		style = green.Bold()
	}
	b := tui.New(tui.WithSize(w, h), flex(tui.Column), tui.WithBorder(tui.BorderRounded), tui.WithFlexShrink(0),
		tui.WithBorderStyle(style), tui.WithBorderTitle(cut(title, w-4)), tui.WithBorderTitleAlign(tui.TextAlignLeft), tui.WithBorderTitleStyle(style),
		tui.WithPaddingTRBL(0, 1, 0, 1))
	for i := first; i < len(lines) && i < first+h-2; i++ {
		b.AddChild(lines[i].element(w-4, i == selected))
	}
	return b
}

func (m *model) panelLines(p panel, w int) []line {
	switch p {
	case panelStatus:
		return m.statusLines()
	case panelServers:
		var out []line
		active, _ := m.activeServer()
		for _, r := range m.serverRows() {
			out = append(out, m.rowLine(r, active.Name, w))
		}
		if len(out) == 0 {
			out = append(out, text(dim, "No servers"))
		}
		return out
	case panelSplit:
		if m.focus != p {
			n := len(m.chosenApps) + len(m.opts.SplitServices)
			return []line{text(plain, "%s, %d selected", m.opts.SplitMode, n)}
		}
		var out []line
		for _, r := range m.splitRows() {
			switch {
			case r.header:
				out = append(out, text(cyan, "%s", r.label))
			case strings.HasPrefix(r.label, "Mode: "):
				out = append(out, text(bold, "%s", r.label))
			case r.checked:
				out = append(out, line{span(green, "[x] "), span(plain, r.label)})
			default:
				out = append(out, line{span(dim, "[ ] "), span(plain, r.label)})
			}
		}
		return out
	case panelOptions:
		if m.focus != p {
			return []line{text(plain, "Kill switch %s, port %d", onOff(m.opts.KillSwitch), m.opts.Port)}
		}
		var out []line
		for _, r := range m.optionRows() {
			out = append(out, line{span(plain, pad(r.label, 19)), span(cyan, r.value)})
		}
		return out
	}
	if !m.core.API.HasKey() {
		return []line{text(dim, "Not logged in")}
	}
	if m.account == nil {
		return []line{text(dim, "No data")}
	}
	if m.focus != p {
		return []line{text(plain, "%d days left, sessions: %d", m.account.DaysLeft, len(m.account.Sessions))}
	}
	var out []line
	for _, r := range m.accountRows() {
		out = append(out, m.accountLine(r))
	}
	return out
}

func (m *model) statusLines() []line {
	if m.busy != "" {
		return []line{text(yellow, "◌ %s", m.busy)}
	}
	if m.status.Stale {
		return []line{text(red, "! Cleanup necessary"), text(dim, "Press d to restore the network")}
	}
	if !m.status.Up {
		out := []line{text(dim, "○ Not connected")}
		if m.exit.IP != "" {
			out = append(out, line{span(dim, "IP "), span(plain, m.exit.IP)})
		}
		return out
	}
	st, dot := m.status.State, green
	if len(m.warnings()) > 0 {
		dot = yellow
	}
	third := line{span(dim, "for "+duration(time.Since(st.Since)))}
	if m.exit.AirVPN {
		third = append(third, span(dim, "  exit "), span(plain, m.exit.IP))
	}
	return []line{
		{span(dot.Bold(), "● Connected "), span(bold, st.Config.Server), span(dim, " "+st.Config.Country)},
		text(plain, "↓ %s  ↑ %s", rate(m.downRate), rate(m.upRate)),
		third,
	}
}

func loadStyle(load int) tui.Style {
	switch {
	case load >= 90:
		return red
	case load >= 70:
		return yellow
	}
	return green
}

func (m *model) serverLine(s api.Server, active string, w int) line {
	mark := span(plain, "  ")
	switch {
	case s.Name == active:
		mark = span(green, "● ")
	case s.Health != "ok":
		mark = span(red, "! ")
	case m.favorite(s.Name):
		mark = span(yellow, "★ ")
	}
	return line{mark, span(plain, pad(s.Name, max(4, w-2-3-loadWidth))), span(cyan, pad(s.CountryCode, 3)),
		span(loadStyle(s.Load), percent(s.Load))}
}

func field(name string, s tui.Style, format string, a ...any) line {
	return line{span(dim, pad(name, 13)), span(s, fmt.Sprintf(format, a...))}
}

func (m *model) detail(w int) (string, []line) {
	var out []line
	for _, warning := range m.warnings() {
		for _, l := range wrap("! "+warning, w) {
			out = append(out, text(yellow, "%s", l))
		}
	}
	if out != nil {
		out = append(out, nil)
	}
	switch m.focus {
	case panelStatus:
		return "Connection", append(append(out, m.connectionDetail()...), m.licenseLines(w)...)
	case panelSplit:
		return "Split tunnel", append(out, m.splitDetail(w)...)
	case panelOptions:
		rows := m.optionRows()
		r := rows[m.cursor[panelOptions]]
		out = append(out, line{span(bold, r.label+": "), span(cyan, r.value)}, nil)
		for _, l := range wrap(r.help, w) {
			out = append(out, text(plain, "%s", l))
		}
		out = append(out, nil)
		for _, l := range wrap("Enter changes the value. a applies the options to the active connection.", w) {
			out = append(out, text(dim, "%s", l))
		}
		return "Options", out
	case panelAccount:
		return "Account", append(out, m.accountDetail()...)
	}
	if r, ok := m.selectedRow(); ok && r.group {
		return r.label, append(out, r.detail()...)
	}
	s, ok := m.selectedServer()
	if !ok {
		return "Servers", append(out, text(dim, "No server is selected"))
	}
	health := green
	if s.Health != "ok" {
		health = red
	}
	out = append(out,
		line{span(bold, s.Location+", "+s.Country), span(health, "  "+s.Health), span(yellow, "  "+s.Warning)},
		line{span(dim, "Load "), span(loadStyle(s.Load), fmt.Sprintf("%d%%", s.Load)), span(dim, "   Users "), span(plain, fmt.Sprint(s.Users)),
			span(dim, "   Capacity "), span(plain, api.FormatBandwidth(s.BWMax))},
		nil)
	if a, ok := m.activeServer(); ok && a.Name == s.Name {
		return s.Name, append(out, m.connectionDetail()...)
	}
	return s.Name, append(out,
		field("Entry", plain, "%s, port %d", s.EntryIP(m.opts.Entry, m.opts.EntryIPv6), m.opts.Port),
		nil, text(dim, "Press c to connect"))
}

func (m *model) connectionDetail() []line {
	ts := field("Tailscale", dim, "not in use")
	if m.tailscale.Running {
		ts = field("Tailscale", plain, "on")
		if m.tailscale.ExitNode {
			ts = field("Tailscale", plain, "on, exit node")
		}
	}
	if !m.status.Up {
		return []line{text(dim, "Not connected"), nil, field("Your IP", plain, "%s", m.exit.IP), ts}
	}
	st := m.status.State
	c := st.Config
	hand := field("Handshake", dim, "press u to read it (root)")
	if t := m.status.Handshake; !t.IsZero() {
		style, age := green, time.Since(t)
		if age > oldHandshake {
			style = red
		}
		hand = field("Handshake", style, "%s ago", duration(age))
	}
	dns := st.DNSMethod
	if dns == "" {
		dns = "not changed"
	}
	exit := field("Exit IP", dim, "…")
	if m.exit.IP != "" {
		exit = field("Exit IP", green, "%s", m.exit.IP)
		if !m.exit.AirVPN {
			exit = field("Exit IP", yellow, "%s (not AirVPN)", m.exit.IP)
		}
	}
	out := []line{
		field("Server", bold, "%s, %s", c.Server, c.Country),
		field("Entry", plain, "%s", c.Endpoint),
		exit, hand,
		field("Traffic", plain, "↓ %s  ↑ %s", size(m.status.RX), size(m.status.TX)),
		nil,
	}
	for _, a := range c.Addresses {
		out = append(out, field("Tunnel IP", plain, "%s", a))
	}
	return append(out,
		field("DNS", plain, "%s (%s)", c.DNS[0], dns),
		field("MTU", plain, "%d", c.MTU),
		field("Device", plain, "%s", c.Device),
		field("Kill switch", plain, "%s", onOff(c.KillSwitch)),
		field("Split tunnel", plain, "%s", c.SplitMode),
		field("Boot", plain, "%s", onOff(m.status.Boot)),
		ts, nil,
		field("State file", plain, "%s", tunnel.StateFile),
		field("Keys", plain, "%s", m.core.Store.Backend()))
}

// licenseLines wraps the texts again for the width, but keeps short lines and the indentation.
func (m *model) licenseLines(w int) []line {
	out := []line{nil, text(dim, "--------------------"), nil, text(dim, "License info:")}
	source := strings.Split(strings.TrimSpace(m.licenses), "\n")
	for i := 0; i < len(source); i++ {
		words := strings.TrimLeft(source[i], " ")
		indent := source[i][:len(source[i])-len(words)]
		// A long line without a period continues on the next line.
		for tui.StringWidth(source[i]) >= fullLine && !strings.HasSuffix(source[i], ".") && i+1 < len(source) {
			next := strings.TrimPrefix(source[i+1], indent)
			if next == "" || next[0] == ' ' || len(next)+len(indent) != len(source[i+1]) {
				break
			}
			words += " " + next
			i++
		}
		if len(indent) > w/2 {
			indent = ""
		}
		for _, part := range wrap(words, w-len(indent)) {
			out = append(out, text(dim, "%s", indent+part))
		}
	}
	return out
}

func (m *model) splitDetail(w int) []line {
	var out []line
	for _, p := range []string{
		"off: all traffic uses the VPN.",
		"exclude: the selected items do not use the VPN.",
		"include: only the selected items use the VPN. DNS requests stay outside.",
		"",
		"You must select an app again after it restarts. Services stay selected. To start a command under the rule: airvpn-tui run -- COMMAND",
		"",
		"Enter changes an item. a applies the selection to the active connection.",
	} {
		for _, l := range wrap(p, w) {
			out = append(out, text(plain, "%s", l))
		}
	}
	return out
}

func (m *model) footer(w int) *tui.Element {
	if m.message != "" {
		style := plain
		if m.isError {
			style = red
		}
		return line{span(style, " "+strings.ReplaceAll(m.message, "\n", "; "))}.element(w, false)
	}
	hints := []string{"c", "connect", "enter", "open", "d", "disconnect", "/", "filter", "s", "sort", "?", "help", "q", "close"}
	switch {
	case m.filterOn:
		hints = []string{"enter", "keep filter", "esc", "clear"}
	case m.focus == panelStatus:
		hints = []string{"j k", "scroll", "e", "export .conf", "d", "disconnect", "u", "handshake", "?", "help", "q", "close"}
	case m.focus == panelSplit, m.focus == panelOptions:
		hints = []string{"enter", "change", "a", "apply", "d", "disconnect", "?", "help", "q", "close"}
	case m.focus == panelAccount && !m.core.API.HasKey():
		hints = []string{"i", "log in", "?", "help", "q", "close"}
	case m.focus == panelAccount:
		hints = []string{"n", "new device", "e", "rename", "w", "renew", "x", "delete/end", "o", "log out", "?", "help", "q", "close"}
	}
	l := line{span(plain, " ")}
	for i := 0; i < len(hints); i += 2 {
		l = append(l, span(blue, hints[i]), span(plain, " "+hints[i+1]+"  "))
	}
	return l.element(w, false)
}

func (d *dialog) lines(w int) []line {
	var out []line
	for _, t := range d.text {
		style := plain
		if strings.HasPrefix(t, "! ") {
			style = red
		}
		for _, l := range wrap(t, w) {
			out = append(out, text(style, "%s", l))
		}
	}
	out = append(out, nil)
	if d.input {
		shown := strings.Repeat(maskRune, min(len(d.value), w-4))
		if !d.masked {
			shown = cut(string(d.value), w-4)
		}
		return append(out, line{span(cyan, "> "), span(plain, shown), span(plain.Reverse(), " ")},
			nil, line{span(blue, "enter"), span(plain, " accept  "), span(blue, "esc"), span(plain, " cancel")})
	}
	return append(out, line{span(blue, "y"), span(plain, " yes  "), span(blue, "n"), span(plain, " no")})
}

func helpLines() []line {
	var out []line
	for _, k := range [][2]string{
		{"j k ↓ ↑", "move"}, {"h l ← → tab", "change the panel"}, {"1 to 5", "go to a panel"}, {"g G", "first, last"},
		{"c", "connect to the selected server"}, {"enter, space", "open or close a group, change an option"}, {"d", "disconnect, or restore the network"}, {"a", "apply changed options"},
		{"/", "filter servers and countries"}, {"s", "sort: name (tree), load, users (list)"}, {"f", "favorite on or off"},
		{"e", "status: export a .conf file for wg-quick"}, {"n e w x", "account: new, rename, renew, delete or end"}, {"i o", "account: log in, log out"}, {"u", "read the handshake (root)"}, {"r", "refresh"}, {"q", "close; the VPN stays on"},
	} {
		out = append(out, line{span(blue, pad(k[0], 14)), span(plain, k[1])})
	}
	return out
}
