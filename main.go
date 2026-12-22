// Command airvpn-tui connects AirVPN servers with WireGuard.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"airvpn-tui/internal/core"
	"airvpn-tui/internal/elevate"
	"airvpn-tui/internal/split"
	"airvpn-tui/internal/tunnel"
	"airvpn-tui/internal/ui"
)

var version = "dev" // The build script sets it.

//go:embed LICENSE
var license string

//go:embed THIRD_PARTY_LICENSES
var thirdParty string // dev/licenses.sh makes it.

const usage = `airvpn-tui - AirVPN with WireGuard

Usage:
  airvpn-tui                  open the interface
  airvpn-tui up [SERVER]      connect; SERVER is a name or a country (ch)
  airvpn-tui down             disconnect
  airvpn-tui status           show the connection; exit code 1 if it is off
  airvpn-tui run -- COMMAND   start a command under the split tunnel rule
  airvpn-tui version          show the version
  airvpn-tui -h, --help       show this text
`

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, "airvpn-tui:", err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(args) == 0 {
		return ui.Run(license + "\n" + thirdParty)
	}
	if wantsHelp(args) {
		fmt.Print(usage)
		return nil
	}
	switch cmd, rest := args[0], args[1:]; {
	case cmd == "up" && len(rest) <= 1:
		return up(ctx, strings.Join(rest, ""))
	case cmd == "down" && len(rest) == 0:
		return down(ctx)
	case cmd == "status" && len(rest) == 0:
		return status()
	case cmd == "run" && len(rest) > 0:
		if rest[0] == "--" {
			rest = rest[1:]
		}
		return runScoped(rest)
	case cmd == "run-in-scope" && len(rest) > 0: // Internal: the second half of run.
		return runInScope(rest)
	case cmd == "helper" && len(rest) == 0: // Internal: the root side.
		return elevate.Serve(os.Stdin, os.Stdout)
	case cmd == "boot-up" && len(rest) == 0: // Internal: for the systemd service.
		return tunnel.BootUp()
	case cmd == "boot-down" && len(rest) == 0:
		return tunnel.Down()
	case cmd == "version":
		fmt.Println(version)
		return nil
	}
	fmt.Fprint(os.Stderr, usage)
	return errors.New("unknown command")
}

// wantsHelp looks only at the first two arguments. Later ones can belong to
// the command that run starts.
func wantsHelp(args []string) bool {
	isHelp := func(a string) bool { return a == "-h" || a == "--help" }
	return args[0] == "help" || isHelp(args[0]) || len(args) > 1 && isHelp(args[1])
}

func up(ctx context.Context, name string) error {
	c, err := core.New()
	if err != nil {
		return err
	}
	o, err := c.Store.Options()
	if err != nil {
		return err
	}
	c.SelectAddress(o)
	if err := c.LoadKey(); err != nil {
		return err
	}
	if name == "" {
		name = o.LastServer
	}
	if name == "" {
		return errors.New("give a server name or a country")
	}
	list, err := c.Servers(ctx)
	if err != nil {
		if list = c.Store.CachedServers(); list == nil {
			return err
		}
	}
	server, err := core.FindServer(list, name)
	if err != nil {
		return err
	}
	st, err := tunnel.ReadState()
	if err != nil {
		return err
	}
	var apps []split.App
	if st != nil {
		apps = st.Config.Apps
	}
	h, err := elevate.StartOnTerminal()
	if err != nil {
		return err
	}
	defer h.Close()
	if err := c.Connect(ctx, h, o, server, apps); err != nil {
		return err
	}
	if st != nil && st.Config.Server != server.Name {
		if err := c.Release(ctx, st.Config.Device, st.Config.Server); err != nil {
			fmt.Fprintln(os.Stderr, "AirVPN did not release the old session:", err)
		}
	}
	o.LastServer = server.Name
	if err := c.Store.SetOptions(o); err != nil {
		return err
	}
	return status()
}

func down(ctx context.Context) error {
	st, err := tunnel.ReadState()
	if err != nil {
		return err
	}
	if st == nil {
		fmt.Println("The VPN is off.")
		return nil
	}
	c, err := core.New()
	if err != nil {
		return err
	}
	h, err := elevate.StartOnTerminal()
	if err != nil {
		return err
	}
	defer h.Close()
	if o, err := c.Store.Options(); err == nil {
		c.SelectAddress(o)
	}
	keyErr := c.LoadKey() // Down must also operate without a key.
	if err := c.Disconnect(h); err != nil {
		return err
	}
	fmt.Println("The VPN is off.")
	if keyErr == nil {
		keyErr = c.Release(ctx, st.Config.Device, st.Config.Server)
	}
	if keyErr != nil {
		fmt.Fprintln(os.Stderr, "AirVPN did not release the session:", keyErr)
	}
	return nil
}

func status() error {
	s, err := tunnel.ReadStatus()
	if err != nil {
		return err
	}
	if s.Stale {
		return errors.New("the VPN stopped without a cleanup; run: airvpn-tui down")
	}
	if !s.Up {
		return errors.New("the VPN is off")
	}
	c := s.State.Config
	fmt.Printf("Connected to %s (%s) for %s\n", c.Server, c.Country, time.Since(s.State.Since).Round(time.Second))
	fmt.Printf("Entry %s, received %d, sent %d bytes\n", c.Endpoint, s.RX, s.TX)
	for _, w := range s.State.Warnings {
		fmt.Println("Warning:", w)
	}
	return nil
}

// runScoped starts this program again in its own systemd scope, so that the
// command and all its children have one cgroup.
func runScoped(args []string) error {
	st, err := tunnel.ReadState()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("give a command")
	}
	if st == nil || st.Config.SplitMode == split.Off {
		return errors.New("connect first, and set split tunneling to exclude or include")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	full := []string{"--scope", "--quiet", "--collect", fmt.Sprintf("--unit=app-airvpn\\x2drun-%d.scope", os.Getpid())}
	if os.Geteuid() != 0 {
		full = append(full, "--user", "--slice=app.slice")
	}
	full = append(full, "--", exe, "run-in-scope")
	cmd := exec.Command("systemd-run", append(full, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// The command decides about Ctrl+C. Do not use signal.Ignore: the command
	// would inherit it.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGINT)
	return cmd.Run()
}

func runInScope(args []string) error {
	path, err := exec.LookPath(args[0])
	if err != nil {
		return err
	}
	group, err := split.OwnCgroup()
	if err != nil {
		return err
	}
	h, err := elevate.StartOnTerminal()
	if err != nil {
		return err
	}
	err = h.AddScope(group)
	h.Close()
	if err != nil {
		return err
	}
	return syscall.Exec(path, args, os.Environ())
}
