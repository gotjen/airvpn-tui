package ui

import (
	"os"
	"time"

	tui "github.com/grindlemire/go-tui"

	"airvpn-tui/internal/core"
)

func userID() int { return os.Getuid() }

func (v *view) Watchers() []tui.Watcher {
	every := func(d time.Duration, f func()) tui.Watcher {
		return tui.OnTimer(d, func() { f(); v.app.MarkDirty() })
	}
	return []tui.Watcher{
		every(statusEvery, v.m.refreshStatus),
		every(serversEvery, func() { v.m.refreshServers(ignore) }),
		every(accountEvery, func() { v.m.refreshAccount(ignore) }),
	}
}

// Run opens the interface. The VPN stays on after it closes.
// The Status panel shows the license texts.
func Run(licenses string) error {
	c, err := core.New()
	if err != nil {
		return err
	}
	opts, err := c.Store.Options()
	if err != nil {
		return err
	}
	c.SelectAddress(opts)
	m := newModel(c, opts)
	m.licenses = licenses
	v := &view{m: m}
	app, err := tui.NewApp(tui.WithRootComponent(v), tui.WithMouse())
	if err != nil {
		return err
	}
	v.app = app
	m.quit = app.Stop
	m.queue = func(f func()) { app.QueueUpdate(func() { f(); app.MarkDirty() }) }
	defer func() { m.helper.Close() }()

	m.loadKey()
	m.refreshStatus()
	m.refreshServers(m.report)
	m.refreshExit(ignore)
	m.refreshTailscale()
	m.refreshSplit()
	return app.Run()
}
