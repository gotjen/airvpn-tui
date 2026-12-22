package ui

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	tui "github.com/grindlemire/go-tui"

	"airvpn-tui/internal/api"
)

const (
	// The API has one planet, and the servers do not name it.
	planet         = "Earth"
	favoritesGroup = "Favorites"
	keySeparator   = "/"

	// The planet and the regions are open at the start.
	openLevels = 2
	countWidth = 4
)

// treeRow is one visible row: a group, or a server.
type treeRow struct {
	key     string // The path in the tree. It identifies the row.
	depth   int
	label   string
	servers []api.Server // One server if it is not a group.
	group   bool
	open    bool
}

// path gives the groups of a server from the top down.
func path(s api.Server) []string { return []string{planet, s.Continent, s.Country, s.Location} }

func join(parts []string) string { return strings.Join(parts, keySeparator) }

// matching applies the filter.
func (m *model) matching() []api.Server {
	words := strings.Fields(strings.ToLower(m.filter))
	var out []api.Server
	for _, s := range m.servers {
		text := strings.ToLower(strings.Join(append(path(s), s.Name, s.CountryCode), " "))
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
			out = append(out, s)
		}
	}
	return out
}

// isOpen is true for the first levels, and for all groups of a filter result.
// The user can change each group.
func (m *model) isOpen(key string, depth int) bool {
	return (depth < openLevels || m.filter != "") != m.toggled[key]
}

// flat is true if the sort order compares all servers, without groups.
func (m *model) flat() bool { return m.opts.Sort != sortModes[0] }

func serverKey(s api.Server) string { return join(append(path(s), s.Name)) }

// serverRows makes the visible rows: the favorites and the tree, or one flat
// list for the sort by load or users.
func (m *model) serverRows() []treeRow {
	list := m.matching()
	if m.flat() {
		var rows []treeRow
		for _, s := range list {
			rows = append(rows, treeRow{key: serverKey(s), label: s.Name, servers: []api.Server{s}})
		}
		m.sortRows(rows)
		return rows
	}
	var rows []treeRow
	var fav []api.Server
	for _, s := range list {
		if m.favorite(s.Name) {
			fav = append(fav, s)
		}
	}
	if len(fav) > 0 {
		open := m.isOpen(favoritesGroup, 0)
		rows = append(rows, treeRow{key: favoritesGroup, label: favoritesGroup, servers: fav, group: true, open: open})
		if open {
			rows = append(rows, m.leaves(fav, favoritesGroup, 1)...)
		}
	}
	return append(rows, m.branch(list, nil)...)
}

func (m *model) branch(list []api.Server, parents []string) []treeRow {
	depth := len(parents)
	if len(list) == 0 {
		return nil
	}
	if depth == len(path(list[0])) {
		return m.leaves(list, join(parents), depth)
	}
	members := map[string][]api.Server{}
	for _, s := range list {
		name := path(s)[depth]
		members[name] = append(members[name], s)
	}
	var groups []treeRow
	for name, servers := range members {
		key := join(append(slices.Clone(parents), name))
		groups = append(groups, treeRow{key: key, depth: depth, label: name, servers: servers, group: true, open: m.isOpen(key, depth)})
	}
	m.sortRows(groups)
	var rows []treeRow
	for _, g := range groups {
		rows = append(rows, g)
		if g.open {
			rows = append(rows, m.branch(g.servers, append(slices.Clone(parents), g.label))...)
		}
	}
	return rows
}

func (m *model) leaves(list []api.Server, parent string, depth int) []treeRow {
	var rows []treeRow
	for _, s := range list {
		rows = append(rows, treeRow{key: parent + keySeparator + s.Name, depth: depth, label: s.Name, servers: []api.Server{s}})
	}
	m.sortRows(rows)
	return rows
}

// sortRows sorts rows of one level.
func (m *model) sortRows(rows []treeRow) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		var x, y int
		switch m.opts.Sort {
		case "load":
			x, y = a.load(), b.load()
		case "users":
			x, y = a.users(), b.users()
		}
		if x != y {
			return x < y
		}
		return a.label < b.label
	})
}

func (r treeRow) users() (n int) {
	for _, s := range r.servers {
		n += s.Users
	}
	return n
}

func (r treeRow) capacity() (n int) {
	for _, s := range r.servers {
		n += s.BWMax
	}
	return n
}

func (r treeRow) load() int {
	if len(r.servers) == 0 {
		return 0
	}
	sum := 0
	for _, s := range r.servers {
		sum += s.Load
	}
	return sum / len(r.servers)
}

func (r treeRow) has(server string) bool {
	return slices.ContainsFunc(r.servers, func(s api.Server) bool { return s.Name == server })
}

func (m *model) selectedRow() (treeRow, bool) {
	rows := m.serverRows()
	if c := m.cursor[panelServers]; c < len(rows) {
		return rows[c], true
	}
	return treeRow{}, false
}

func (m *model) selectedServer() (api.Server, bool) {
	if r, ok := m.selectedRow(); ok && !r.group {
		return r.servers[0], true
	}
	return api.Server{}, false
}

func (m *model) toggleGroup(key string) { m.toggled[key] = !m.toggled[key] }

// keepRow does a change and then puts the cursor on the same row again.
func (m *model) keepRow(change func()) {
	old, ok := m.selectedRow()
	change()
	if ok {
		for i, r := range m.serverRows() {
			if r.key == old.key {
				m.cursor[panelServers] = i
				return
			}
		}
	}
	m.clampCursors()
}

// setFilter changes the filter. While there is a filter, the cursor goes to
// the first server, so that Enter connects it.
func (m *model) setFilter(text string) {
	if text == m.filter {
		return
	}
	selected, ok := m.selectedServer()
	m.filter, m.toggled = text, map[string]bool{}
	m.cursor[panelServers] = 0
	if text != "" {
		m.cursor[panelServers] = max(0, slices.IndexFunc(m.serverRows(), func(r treeRow) bool { return !r.group }))
	} else if ok {
		m.reveal(selected)
	}
}

// changeSort keeps the selected server. From a group, it goes to the top.
func (m *model) changeSort() {
	s, ok := m.selectedServer()
	m.opts.Sort = next(sortModes, m.opts.Sort)
	m.cursor[panelServers] = 0
	if ok {
		m.reveal(s)
	}
}

// reveal opens the groups of a server and selects it.
func (m *model) reveal(s api.Server) {
	p := path(s)
	for i := 0; i < len(p) && !m.flat(); i++ {
		if key := join(p[:i+1]); !m.isOpen(key, i) {
			m.toggleGroup(key)
		}
	}
	key := serverKey(s)
	for i, r := range m.serverRows() {
		if r.key == key {
			m.cursor[panelServers] = i
		}
	}
}

func (m *model) rowLine(r treeRow, active string, w int) line {
	indent := strings.Repeat("  ", r.depth)
	if !r.group {
		return append(line{span(plain, indent)}, m.serverLine(r.servers[0], active, w-len(indent))...)
	}
	arrow, name := "▸ ", plain
	if r.open {
		arrow = "▾ "
	} else if r.has(active) {
		name = green // The active server is in this closed group.
	}
	if r.depth < openLevels {
		name = name.Bold()
	}
	return line{span(dim, indent+arrow), span(name, pad(r.label, max(4, w-len(indent)-2-countWidth-loadWidth))),
		span(dim, fmt.Sprintf("%*d", countWidth, len(r.servers))), span(loadStyle(r.load()), percent(r.load()))}
}

func percent(n int) string { return fmt.Sprintf("%*s", loadWidth, fmt.Sprintf("%d%%", n)) }

func (r treeRow) detail() []line {
	out := []line{
		field("Servers", plain, "%d", len(r.servers)),
		field("Average load", loadStyle(r.load()), "%d%%", r.load()),
		field("Users", plain, "%d", r.users()),
		field("Capacity", plain, "%s", api.FormatBandwidth(r.capacity())),
	}
	var best *api.Server
	for i, s := range r.servers {
		if s.Health == "ok" && (best == nil || s.Load < best.Load) {
			best = &r.servers[i]
		}
	}
	if best != nil {
		out = append(out, field("Lowest load", plain, "%s, %s (%d%%)", best.Name, best.Location, best.Load))
	}
	action := "open"
	if r.open {
		action = "close"
	}
	return append(out, nil, line{span(tui.NewStyle().Dim(), "Press Enter to "+action+" the group")})
}
