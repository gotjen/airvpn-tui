package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"airvpn-tui/internal/api"
	"airvpn-tui/internal/elevate"
	"airvpn-tui/internal/split"
	"airvpn-tui/internal/tunnel"
)

const maxConfName = 15

// exportServer is the selected server, so that a user can export many servers
// while one is connected. Then the connected server, then the last one.
func (m *model) exportServer() (api.Server, bool) {
	if s, ok := m.selectedServer(); ok {
		return s, true
	}
	if s, ok := m.activeServer(); ok {
		return s, true
	}
	return m.server(m.opts.LastServer)
}

func (m *model) startExport() {
	s, ok := m.exportServer()
	if !ok {
		m.info("Select a server in the Servers panel first")
		return
	}
	m.askExport(s, defaultConfName(s.Name), "")
}

func defaultConfName(server string) string {
	name := strings.ReplaceAll(strings.ToLower(server), " ", "-")
	return name[:min(len(name), maxConfName)]
}

func (m *model) askExport(s api.Server, name, problem string) {
	text := []string{fmt.Sprintf("Server: %s, %s", s.Name, s.Country),
		"Directory: " + tunnel.ExportDir, "The network does not change. The file has the private key of this device."}
	if m.opts.KillSwitch || m.opts.SplitMode != split.Off {
		text = append(text, "The file has no kill switch and no split tunnel.")
	}
	if problem != "" {
		text = append(text, "! "+problem)
	}
	text = append(text, "", "Name, without .conf:")
	m.dialog = &dialog{title: "Export a config for wg-quick", text: text, input: true, value: []rune(name), submit: func(name string) {
		if err := tunnel.CheckConfName(name); err != nil {
			m.askExport(s, name, err.Error())
			return
		}
		m.export(s, name, false)
	}}
}

func (m *model) export(s api.Server, name string, replace bool) {
	o, exists := m.opts, false
	path := tunnel.ExportDir + "/" + name + ".conf"
	m.withRoot("Export "+path, func(ctx context.Context, h *elevate.Helper) error {
		err := m.core.Export(ctx, h, o, s, name, replace)
		if errors.Is(err, tunnel.ErrExists) {
			exists = true
			return nil
		}
		return err
	}, func() {
		if !exists {
			m.info("Saved %s", path)
			return
		}
		m.dialog = &dialog{title: "Replace the file?", text: []string{path + " exists.", "! Its content will be lost."},
			submit: func(string) { m.export(s, name, true) }}
	})
}
