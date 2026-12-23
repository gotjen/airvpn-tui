package ui

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tui "github.com/grindlemire/go-tui"
	"github.com/zalando/go-keyring"

	"airvpn-tui/internal/api"
	"airvpn-tui/internal/core"
	"airvpn-tui/internal/store"
	"airvpn-tui/internal/tunnel"
)

// One false keyring for all tests, because background work can outlast a test.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

func testModel(t *testing.T) *model {
	t.Helper()
	d := t.TempDir()
	t.Setenv("HOME", d) // No test may use the real files.
	t.Setenv("XDG_CONFIG_HOME", d)
	t.Setenv("XDG_CACHE_HOME", d)
	c, err := core.New()
	if err != nil {
		t.Fatal(err)
	}
	c.API.Base = "http://127.0.0.1:0/" // No test may reach the real API.
	o, err := c.Store.Options()
	if err != nil {
		t.Fatal(err)
	}
	m := newModel(c, o)
	m.queue = func(func()) {} // Drop background results. A test can set its own queue.
	m.servers = []api.Server{
		{Name: "Achernar", Country: "Switzerland", CountryCode: "ch", Location: "Zurich", Continent: "Europe", Load: 96, Health: "ok", V4In1: "192.0.2.1", V4In3: "192.0.2.3"},
		{Name: "Caelum", Country: "Austria", CountryCode: "at", Location: "Vienna", Continent: "Europe", Load: 38, Health: "ok", V4In1: "192.0.2.2"},
		{Name: "Broken", Country: "Austria", CountryCode: "at", Location: "Vienna", Continent: "Europe", Load: 1, Health: "error", Warning: "Down", V4In1: "192.0.2.9"},
	}
	return m
}

func press(m *model, keys string) {
	for _, r := range keys {
		k := tui.KeyEvent{Key: tui.KeyRune, Rune: r}
		switch r {
		case '\n':
			k = tui.KeyEvent{Key: tui.KeyEnter}
		case '\x1b':
			k = tui.KeyEvent{Key: tui.KeyEscape}
		case '\b':
			k = tui.KeyEvent{Key: tui.KeyBackspace}
		}
		m.key(k)
	}
}

// tree shows the visible rows: groups with + or -, one space for each level.
func tree(m *model) string {
	var out []string
	for _, r := range m.serverRows() {
		mark := map[bool]string{true: "-", false: "+"}[r.open]
		if !r.group {
			mark = ""
		}
		out = append(out, strings.Repeat(" ", r.depth)+mark+r.label)
	}
	return strings.Join(out, "\n")
}

func wantTree(t *testing.T, m *model, what string, rows ...string) {
	t.Helper()
	if got := tree(m); got != strings.Join(rows, "\n") {
		t.Errorf("%s:\n%s", what, got)
	}
}

func selected(m *model) string { r, _ := m.selectedRow(); return r.key }

func TestTreeOpensAndCloses(t *testing.T) {
	m := testModel(t)
	wantTree(t, m, "start", "-Earth", " -Europe", "  +Austria", "  +Switzerland")
	press(m, "jj\nj\n")
	wantTree(t, m, "open", "-Earth", " -Europe", "  -Austria", "   -Vienna", "    Broken", "    Caelum", "  +Switzerland")
	press(m, "g\n")
	wantTree(t, m, "close", "+Earth")
}

func TestFilterOpensGroups(t *testing.T) {
	m := testModel(t)
	press(m, "/swi")
	wantTree(t, m, "filter", "-Earth", " -Europe", "  -Switzerland", "   -Zurich", "    Achernar")
	if s, ok := m.selectedServer(); !ok || s.Name != "Achernar" {
		t.Error("c would not connect:", s.Name)
	}
	press(m, "\n\x1b") // Without the filter, the server stays selected.
	wantTree(t, m, "after", "-Earth", " -Europe", "  +Austria", "  -Switzerland", "   -Zurich", "    Achernar")
	if got := selected(m); got != "Earth/Europe/Switzerland/Zurich/Achernar" {
		t.Error(got)
	}
	press(m, "/zzz\nc") // No result: c must do nothing.
	if m.busy != "" {
		t.Error(m.busy)
	}
}

func TestSortByLoadIsOneList(t *testing.T) {
	m := testModel(t)
	press(m, "s") // The cursor is on a group, so it goes to the top.
	wantTree(t, m, "load", "Broken", "Caelum", "Achernar")
	if m.cursor[panelServers] != 0 {
		t.Error(m.cursor)
	}
	press(m, "/aus\n")
	wantTree(t, m, "load with filter", "Broken", "Caelum")
	press(m, "j\x1bss") // Back to the tree. Caelum stays selected.
	wantTree(t, m, "name", "-Earth", " -Europe", "  -Austria", "   -Vienna", "    Broken", "    Caelum", "  +Switzerland")
	if got := selected(m); got != "Earth/Europe/Austria/Vienna/Caelum" {
		t.Error(got)
	}
	press(m, "s")
	if got := selected(m); got != "Earth/Europe/Austria/Vienna/Caelum" {
		t.Error("list:", got)
	}
	if o, _ := m.core.Store.Options(); o.Sort != "load" {
		t.Error("not saved:", o.Sort)
	}
}

func TestFavorite(t *testing.T) {
	m := testModel(t)
	press(m, "/caelum\n\x1bf")
	if got := tree(m); !strings.HasPrefix(got, "-Favorites\n Caelum\n-Earth") {
		t.Error(got)
	}
	if got := selected(m); got != "Earth/Europe/Austria/Vienna/Caelum" {
		t.Error("the cursor moved:", got)
	}
	if o, _ := m.core.Store.Options(); !slices.Equal(o.Favorites, []string{"Caelum"}) {
		t.Error("not saved:", o)
	}
}

func TestPasswordIsMasked(t *testing.T) {
	m := testModel(t)
	loop := make(chan func(), 1)
	m.queue = func(f func()) { loop <- f }
	got := make(chan string, 1)
	go func() {
		p, _ := m.askPassword("Connect")(true)
		got <- string(p)
	}()
	(<-loop)()
	press(m, "qx\bd?")
	var shown strings.Builder
	for _, l := range m.dialog.lines(40) {
		for _, s := range l {
			shown.WriteString(s.Text)
		}
	}
	if s := shown.String(); !strings.Contains(s, "•••") || strings.Contains(s, "qd?") || !strings.Contains(s, "Wrong password") {
		t.Error(s)
	}
	press(m, "\n")
	if p := <-got; p != "qd?" || m.dialog != nil {
		t.Errorf("password %q", p)
	}
}

func TestServerWithErrorIsRefused(t *testing.T) {
	m := testModel(t)
	press(m, "/broken\nc")
	if m.busy != "" || !m.isError || !strings.Contains(m.message, "Broken") {
		t.Error(m.busy, m.message)
	}
}

func TestChangedOptionsGiveWarning(t *testing.T) {
	m := testModel(t)
	m.status = tunnel.Status{Up: true, State: &tunnel.State{Config: tunnel.Config{
		Server: "Achernar", Endpoint: "192.0.2.1:1637", Addresses: []string{"10.0.0.2/32", "fd00::2/128"},
		DNS: []string{"10.128.0.1"}, MTU: 1320, Keepalive: 15, SplitMode: "off"}}}
	if m.changed() {
		t.Error("warning without a change")
	}
	press(m, "4\n") // Kill switch.
	if !m.opts.KillSwitch || !m.changed() {
		t.Error("no warning after a change")
	}
}

func TestEntryChangeKeepsValidPort(t *testing.T) {
	m := testModel(t)
	m.opts.Entry, m.opts.Port = 3, 51820
	m.optionRows()[2].change()
	if m.opts.Entry != 1 || m.opts.Port != 1637 {
		t.Error(m.opts.Entry, m.opts.Port)
	}
}

// screen renders without a terminal.
func screen(m *model, w, h int) string {
	v := &view{m: m}
	buf := tui.NewBuffer(w, h)
	v.layout(w, h).RenderTo(buf, w, h)
	return buf.String()
}

func TestLayout(t *testing.T) {
	m := testModel(t)
	press(m, "/achernar\n")
	s := screen(m, 100, 30)
	for _, want := range []string{"[1]─Status", "[5]─Account", "Zurich, Switzerland", "192.0.2.1, port 1637", "connect", "96%"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q is missing in:\n%s", want, s)
		}
	}
	for p := range panelCount {
		m.setFocus(p)
		for _, size := range [][2]int{{100, 30}, {60, 20}, {20, 8}, {5, 3}} {
			screen(m, size[0], size[1]) // Must not panic.
		}
	}
	if os.Getenv("SHOW") != "" {
		t.Log("\n" + s)
	}
}

func TestCutAndWrap(t *testing.T) {
	if got := cut("abcdef", 4); got != "abc…" {
		t.Error(got)
	}
	if got := wrap("aa bb cc", 5); !slices.Equal(got, []string{"aa bb", "cc"}) {
		t.Error(got)
	}
}

func TestOldExitAddressIsDropped(t *testing.T) {
	m := testModel(t)
	answers := []string{"192.0.2.1", "192.0.2.2"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"ip":%q}`, answers[0])
		answers = answers[1:]
	}))
	defer srv.Close()
	m.core.API.Base = srv.URL + "/"
	loop := make(chan func(), 1)
	m.queue = func(f func()) { loop <- f }
	m.refreshExit(ignore)
	old := <-loop
	m.refreshExit(ignore)
	(<-loop)()
	old() // The first answer arrives last.
	if m.exit.IP != "192.0.2.2" {
		t.Error(m.exit.IP)
	}
}

func TestMessageGoesAwayAfterKey(t *testing.T) {
	m := testModel(t)
	m.info("Done")
	press(m, "j")
	if m.message != "" {
		t.Error(m.message)
	}
}

func TestSessionDetails(t *testing.T) {
	m := testModel(t)
	m.core.API.SetKey("test")
	m.account = &api.UserInfo{Login: "x", DaysLeft: 100, Sessions: []api.Session{
		{Device: "pc", Server: "Achernar", Since: time.Now().Add(-2 * time.Hour).Unix(), Read: 1000, Write: 5000000, SpeedWrite: 125000, ExitV4: "192.0.2.50"},
		{Device: "phone", Server: "Achernar"},
	}}
	m.devices = []api.Device{{Name: "pc", ID: "1", Status: "ready"}, {Name: "phone", ID: "2", Status: "renew"}}
	press(m, "5jjjj") // Header, two devices, header, session.
	s := screen(m, 100, 34)
	for _, want := range []string{"Active sessions", "2 h 0 min", "↓ 5.0 MB  ↑ 1.0 kB", "1.0 Mb/s", "192.0.2.50", "ok, load 96%"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q is missing in:\n%s", want, s)
		}
	}
	press(m, "\n")
	if m.dialog != nil {
		t.Error("Enter must not end a session")
	}
	press(m, "x")
	if m.dialog == nil || !strings.Contains(strings.Join(m.dialog.text, " "), "Other devices") {
		t.Error("no warning for the other device")
	}
}

func TestClickOpensGroup(t *testing.T) {
	m := testModel(t)
	v := &view{m: m, app: &tui.App{}}
	v.layout(100, 30)
	click := func(row int) {
		v.HandleMouse(tui.MouseEvent{Button: tui.MouseLeft, Action: tui.MousePress, X: 5, Y: statusHeight + 1 + row})
	}
	click(2)
	wantTree(t, m, "click on Austria", "-Earth", " -Europe", "  -Austria", "   +Vienna", "  +Switzerland")
	click(12) // Below the last row.
	wantTree(t, m, "click below", "-Earth", " -Europe", "  -Austria", "   +Vienna", "  +Switzerland")
}

func TestEnterDoesNotConnect(t *testing.T) {
	m := testModel(t)
	press(m, "/caelum\n\n ")
	if m.busy != "" || !strings.Contains(m.message, "Press c") {
		t.Error(m.busy, m.message)
	}
	press(m, "4c") // Not in the Servers panel.
	if m.busy != "" {
		t.Error(m.busy)
	}
}

func TestDeviceDialogs(t *testing.T) {
	m := testModel(t)
	m.core.API.SetKey("test")
	m.opts.Device = "pc"
	m.account = &api.UserInfo{}
	m.devices = []api.Device{{Name: "pc", ID: "1", Status: "ready"}, {Name: "phone", ID: "2", Status: "renew"}}
	press(m, "5jx")
	if m.dialog == nil || !strings.Contains(strings.Join(m.dialog.text, " "), "device of this PC") {
		t.Fatal("no strong warning for the own device")
	}
	press(m, "nj") // No. Then the device that is not ready.
	for _, k := range "ewx" {
		if press(m, string(k)); m.dialog != nil || !strings.Contains(m.message, "Wait") {
			t.Errorf("%c: change of a device that is not ready", k)
		}
	}
	press(m, "nPhone\n") // The name exists.
	if m.dialog == nil || !strings.Contains(strings.Join(m.dialog.text, " "), "exists") || m.busy != "" {
		t.Error("accepted a name that exists")
	}
	press(m, "tablet\n")
	if m.dialog != nil || m.busy != "Add tablet" {
		t.Error(m.busy)
	}
}

func TestRefreshReportsTheEnd(t *testing.T) {
	m := testModel(t)
	press(m, "r")
	if m.message != "Refreshing" || m.refresh == 0 {
		t.Fatal(m.message, m.refresh)
	}
	for m.refresh > 1 {
		m.refreshed(nil)
	}
	m.refreshed(errors.New("no answer"))
	if m.message != "no answer" || !m.isError {
		t.Error(m.message)
	}
}

func TestOnionFailureAsks(t *testing.T) {
	m := testModel(t)
	m.core.API.SetKey("test")
	m.core.API.UseOnion("127.0.0.1:1")
	m.fail(fmt.Errorf("x: %w", api.ErrOnion))
	if m.dialog == nil || !m.core.API.OnionInUse() {
		t.Fatal("the user must decide")
	}
	press(m, "n")
	m.fail(api.ErrOnion)
	if m.dialog != nil || !m.core.API.OnionInUse() {
		t.Error("asked again after no")
	}
	m.keepTor = false
	m.fail(api.ErrOnion)
	press(m, "y")
	if m.core.API.OnionInUse() {
		t.Error("still on Tor after yes")
	}
}

// pump runs background results until the condition is true.
func pump(t *testing.T, queue chan func(), what string, ok func() bool) {
	t.Helper()
	limit := time.After(5 * time.Second)
	for !ok() {
		select {
		case f := <-queue:
			f()
		case <-limit:
			t.Fatal("no result: " + what)
		}
	}
}

func TestLogoutAndLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch key := r.Header.Get("API-KEY"); {
		case key != "old" && key != "new":
			fmt.Fprint(w, `{"error":"wrong key"}`)
		case strings.Contains(r.URL.Path, "devices"):
			fmt.Fprint(w, `{"devices":[]}`)
		default:
			fmt.Fprintf(w, `{"user":{"login":"user-%s","expiration_days":100}}`, key)
		}
	}))
	defer srv.Close()
	m := testModel(t)
	queue := make(chan func(), 100)
	m.queue = func(f func()) { queue <- f }
	m.core.API.Base = srv.URL + "/"
	m.core.Store.SetAPIKey("old")
	m.core.Store.SetDeviceKeys(store.DeviceKeys{Device: "pc"})
	m.core.API.SetKey("old")
	m.account, m.devices = &api.UserInfo{Login: "user-old"}, []api.Device{{Name: "pc"}}

	press(m, "5i")
	if m.dialog != nil {
		t.Fatal("login without a logout")
	}
	press(m, "on")
	if !m.core.API.HasKey() {
		t.Fatal("logged out after no")
	}
	m.refreshAccount(ignore) // Its answer arrives after the logout.
	late := <-queue
	press(m, "oy")
	pump(t, queue, "logout", func() bool { return !m.core.API.HasKey() && m.dialog != nil })
	late()
	if m.account != nil || m.devices != nil {
		t.Error("the old account is still there")
	}
	if _, err := m.core.Store.APIKey(); !errors.Is(err, store.ErrNotFound) {
		t.Error("API key:", err)
	}
	if _, err := m.core.Store.DeviceKeys(); !errors.Is(err, store.ErrNotFound) {
		t.Error("WireGuard keys:", err)
	}
	if err := m.core.LoadKey(); err != core.ErrNoKey {
		t.Error("a restart logs in again:", err)
	}
	if m.dialog == nil || !m.dialog.masked {
		t.Fatal("no request for a new key")
	}

	press(m, "bad\n")
	pump(t, queue, "wrong key", func() bool { return m.dialog != nil })
	if m.core.API.HasKey() || !strings.Contains(strings.Join(m.dialog.text, " "), "wrong key") {
		t.Error("wrong key:", m.dialog.text)
	}
	press(m, "\x1bi")
	press(m, "new\n")
	pump(t, queue, "login", func() bool { return m.account != nil })
	if m.account.Login != "user-new" || m.busy != "" {
		t.Error(m.account.Login, m.busy)
	}
	if k, err := m.core.Store.APIKey(); k != "new" || err != nil {
		t.Error("not stored:", k, err)
	}
}

func TestLogoutWarnsAboutTheVPN(t *testing.T) {
	m := testModel(t)
	m.core.API.SetKey("test")
	m.status = tunnel.Status{Up: true, Boot: true, State: &tunnel.State{}}
	m.askLogout()
	text := strings.Join(m.dialog.text, " ")
	if !strings.Contains(text, "disconnects the VPN") || !strings.Contains(text, "start at boot") || !strings.Contains(text, tunnel.ExportDir) {
		t.Error(text)
	}
}

func TestLicensesInStatusPanel(t *testing.T) {
	m := testModel(t)
	m.licenses = "MIT License\n" + strings.Repeat("filler\n", 100) + "    " + strings.Repeat("long ", 30) + "\nlast line\n"
	if s := screen(m, 100, 30); strings.Contains(s, "License info") {
		t.Error("the Servers panel shows the licenses")
	}
	press(m, "1")
	s := screen(m, 100, 30)
	order := []int{strings.Index(s, "Tailscale"), strings.Index(s, "--------------------"), strings.Index(s, "License info:"), strings.Index(s, "MIT License")}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Errorf("order %v in:\n%s", order, s)
	}
	for _, l := range m.licenseLines(40) {
		for _, p := range l {
			if p.Style != dim || tui.StringWidth(p.Text) > 40 {
				t.Errorf("style or width of %q", p.Text)
			}
		}
	}
	press(m, "G")
	if s = screen(m, 100, 30); !strings.Contains(s, "last line") || strings.Contains(s, "License info") {
		t.Errorf("no scroll to the end:\n%s", s)
	}
	press(m, "21")
	if s = screen(m, 100, 30); !strings.Contains(s, "License info") {
		t.Error("the pane does not start at the top again")
	}
}

func TestWheelScrollsLicenses(t *testing.T) {
	m := testModel(t)
	m.licenses = strings.Repeat("filler\n", 100)
	v := &view{m: m, app: &tui.App{}}
	mouse := func(b tui.MouseButton, x, y int) {
		v.layout(100, 30)
		v.HandleMouse(tui.MouseEvent{Button: b, Action: tui.MousePress, X: x, Y: y})
	}
	mouse(tui.MouseWheelDown, 80, 10) // The Servers panel has the focus.
	if m.cursor[panelStatus] != 0 {
		t.Error("scrolled without the focus")
	}
	press(m, "1")
	mouse(tui.MouseWheelDown, 80, 10)
	mouse(tui.MouseWheelDown, 5, 2)
	mouse(tui.MouseLeft, 80, 10)
	mouse(tui.MouseLeft, 5, 2)
	if m.cursor[panelStatus] != 6 {
		t.Error("position:", m.cursor[panelStatus])
	}
	mouse(tui.MouseLeft, 5, statusHeight+2)
	if m.focus != panelServers {
		t.Error("a click must still change the panel")
	}
}

func TestLicenseTextIsComplete(t *testing.T) {
	data, err := os.ReadFile("../../THIRD_PARTY_LICENSES")
	if err != nil {
		t.Fatal(err)
	}
	m := testModel(t)
	m.licenses = string(data)
	for _, w := range []int{40, 72, 200} {
		var shown strings.Builder
		for _, l := range m.licenseLines(w)[4:] { // Without the heading.
			for _, s := range l {
				shown.WriteString(s.Text + " ")
			}
		}
		if !slices.Equal(strings.Fields(shown.String()), strings.Fields(string(data))) {
			t.Errorf("width %d: words are missing", w)
		}
	}
}

func TestExportAsksForName(t *testing.T) {
	m := testModel(t)
	press(m, "1e") // The cursor is on a group, and no server is known.
	if m.dialog != nil {
		t.Fatal("no server, but a dialog")
	}
	press(m, "/caelum\n1e")
	if m.dialog == nil || string(m.dialog.value) != "caelum" || !strings.Contains(m.dialog.text[0], "Caelum") {
		t.Fatal(m.dialog)
	}
	press(m, "/\n")
	if m.dialog == nil || m.busy != "" || !strings.Contains(strings.Join(m.dialog.text, " "), "! ") {
		t.Error("accepted a bad name")
	}
	press(m, "\x1b2e")
	if m.dialog != nil {
		t.Error("e must operate only in the Status panel")
	}
}
