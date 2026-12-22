// Package elevate runs the root helper and sends typed requests to it.
package elevate

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"airvpn-tui/internal/tunnel"
)

const (
	opUp     = "up"
	opDown   = "down"
	opStatus = "status"
	opScope  = "scope"
	opBoot   = "boot"
	opExport = "export"

	codeNoHandshake = "no-handshake"
	codeExists      = "exists"
	helperPath      = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/run/current-system/sw/bin"
	prompt          = "airvpn-tui password: "
	maxRequest      = 1 << 20
	promptPoll      = 30 * time.Millisecond
)

// ErrCancelled means that the user closed the password request.
var ErrCancelled = errors.New("cancelled")

type request struct {
	Op   string       `json:"op"`
	Spec *tunnel.Spec `json:"spec,omitempty"`
	Path string       `json:"path,omitempty"`
	// Name and Replace are for an export.
	Name    string `json:"name,omitempty"`
	Replace bool   `json:"replace,omitempty"`
}

type response struct {
	Ready  bool           `json:"ready,omitempty"`
	Error  string         `json:"error,omitempty"`
	Code   string         `json:"code,omitempty"`
	Status *tunnel.Status `json:"status,omitempty"`
}

func handle(r request) response {
	var err error
	var out response
	switch r.Op {
	case opUp:
		if r.Spec == nil {
			err = errors.New("no connection data")
		} else {
			err = tunnel.Up(*r.Spec)
		}
	case opDown:
		err = tunnel.Down()
	case opBoot:
		if r.Spec == nil {
			err = tunnel.DisableBoot()
		} else {
			err = tunnel.EnableBoot(*r.Spec)
		}
	case opExport:
		if r.Spec == nil {
			err = errors.New("no connection data")
		} else {
			err = tunnel.Export(*r.Spec, r.Name, r.Replace)
		}
	case opScope:
		err = tunnel.AddScope(r.Path)
	case opStatus:
		var s tunnel.Status
		s, err = tunnel.ReadStatus()
		out.Status = &s
	default:
		err = fmt.Errorf("unknown request %q", r.Op)
	}
	if err != nil {
		out.Error = err.Error()
		if errors.Is(err, tunnel.ErrNoHandshake) {
			out.Code = codeNoHandshake
		}
		if errors.Is(err, tunnel.ErrExists) {
			out.Code = codeExists
		}
	}
	return out
}

// Serve is the root side. It stops when the input closes.
func Serve(in io.Reader, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("the helper needs root")
	}
	if err := os.Setenv("PATH", helperPath); err != nil {
		return err
	}
	// Complete a network change also if the terminal closes.
	signal.Ignore(syscall.SIGINT, syscall.SIGHUP, syscall.SIGPIPE)
	enc := json.NewEncoder(out)
	if err := enc.Encode(response{Ready: true}); err != nil {
		return err
	}
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, maxRequest)
	for lines.Scan() {
		var r request
		resp := response{Error: "invalid request"}
		if json.Unmarshal(lines.Bytes(), &r) == nil {
			resp = handle(r)
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return lines.Err()
}

// Helper is the user side.
type Helper struct {
	mu    sync.Mutex
	in    io.WriteCloser
	out   *bufio.Reader
	close func()
}

func (h *Helper) call(r request) (response, error) {
	if h.in == nil { // This process is root already.
		return result(handle(r))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	b, err := json.Marshal(r)
	if err != nil {
		return response{}, err
	}
	if _, err := h.in.Write(append(b, '\n')); err != nil {
		return response{}, fmt.Errorf("the root helper stopped: %w", err)
	}
	line, err := h.out.ReadBytes('\n')
	if err != nil {
		return response{}, fmt.Errorf("the root helper stopped: %w", err)
	}
	var resp response
	if err := json.Unmarshal(line, &resp); err != nil {
		return response{}, err
	}
	return result(resp)
}

func result(r response) (response, error) {
	switch {
	case r.Code == codeNoHandshake:
		return r, fmt.Errorf("%w%s", tunnel.ErrNoHandshake, strings.TrimPrefix(r.Error, tunnel.ErrNoHandshake.Error()))
	case r.Code == codeExists:
		return r, tunnel.ErrExists
	case r.Error != "":
		return r, errors.New(r.Error)
	}
	return r, nil
}

func (h *Helper) Up(s tunnel.Spec) error { _, err := h.call(request{Op: opUp, Spec: &s}); return err }
func (h *Helper) Down() error            { _, err := h.call(request{Op: opDown}); return err }
func (h *Helper) AddScope(p string) error {
	_, err := h.call(request{Op: opScope, Path: p})
	return err
}

// Boot starts this connection at each boot. Nil stops that.
func (h *Helper) Boot(s *tunnel.Spec) error {
	_, err := h.call(request{Op: opBoot, Spec: s})
	return err
}

// Export writes a wg-quick config. It returns tunnel.ErrExists if the name is
// in use and replace is false.
func (h *Helper) Export(s tunnel.Spec, name string, replace bool) error {
	_, err := h.call(request{Op: opExport, Spec: &s, Name: name, Replace: replace})
	return err
}

func (h *Helper) Status() (tunnel.Status, error) {
	r, err := h.call(request{Op: opStatus})
	if err != nil || r.Status == nil {
		return tunnel.Status{}, err
	}
	return *r.Status, nil
}

// Close stops the helper. The VPN stays on.
func (h *Helper) Close() {
	if h != nil && h.close != nil {
		h.close()
	}
}

func command() (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if p, err := exec.LookPath("sudo"); err == nil {
		return exec.Command(p, "-p", prompt, "--", exe, "helper"), nil
	}
	if p, err := exec.LookPath("doas"); err == nil {
		return exec.Command(p, "--", exe, "helper"), nil
	}
	return nil, errors.New("sudo or doas is necessary; or start airvpn-tui as root")
}

// StartOnTerminal lets sudo ask on the terminal of the user (for commands).
func StartOnTerminal() (*Helper, error) {
	if os.Geteuid() == 0 {
		return &Helper{}, nil
	}
	cmd, err := command()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	h, err := pipes(cmd)
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h.close = func() { h.in.Close(); _ = cmd.Wait() }
	if err := h.waitReady(); err != nil {
		h.Close()
		return nil, errors.New("no root permission")
	}
	return h, nil
}

func pipes(cmd *exec.Cmd) (*Helper, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	return &Helper{in: in, out: bufio.NewReader(out)}, nil
}

func (h *Helper) waitReady() error {
	line, err := h.out.ReadBytes('\n')
	if err != nil {
		return err
	}
	var r response
	if err := json.Unmarshal(line, &r); err != nil || !r.Ready {
		return errors.New("unexpected reply from the root helper")
	}
	return nil
}

// Ask gets a password from the user. Retry is true after a wrong password.
// It returns false if the user cancels.
type Ask func(retry bool) (password []byte, ok bool)

// StartWithPrompt runs sudo on a private terminal and sends the password
// from ask to it. The password goes nowhere else.
func StartWithPrompt(ask Ask) (*Helper, error) {
	if os.Geteuid() == 0 {
		return &Helper{}, nil
	}
	cmd, err := command()
	if err != nil {
		return nil, err
	}
	return startWithPrompt(cmd, ask)
}

func startWithPrompt(cmd *exec.Cmd, ask Ask) (*Helper, error) {
	master, tty, err := pty.Open()
	if err != nil {
		return nil, err
	}
	h, err := pipes(cmd)
	if err != nil {
		return nil, errors.Join(err, master.Close(), tty.Close())
	}
	cmd.Stderr = tty
	cmd.ExtraFiles = []*os.File{tty}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
	err = cmd.Start()
	tty.Close()
	if err != nil {
		master.Close()
		return nil, err
	}
	ready := make(chan error, 1)
	go func() { ready <- h.waitReady() }()
	screen := &screen{}
	go screen.read(master)
	h.close = func() {
		h.in.Close()
		// sudo runs as root, so a signal from here has no effect. The end of
		// its terminal stops it.
		master.Close()
		go func() { _ = cmd.Wait() }()
	}
	for retry := false; ; {
		select {
		case err := <-ready:
			if err == nil {
				return h, nil
			}
			h.Close()
			return nil, screen.failure()
		case <-time.After(promptPoll):
		}
		if !screen.asks(master) {
			continue
		}
		password, ok := ask(retry)
		if !ok {
			h.Close()
			return nil, ErrCancelled
		}
		screen.clear()
		_, err := master.Write(append(password, '\n'))
		clear(password)
		if err != nil {
			h.Close()
			return nil, screen.failure()
		}
		retry = true
	}
}

// screen keeps what sudo wrote since the last password.
type screen struct {
	mu   sync.Mutex
	text []byte
	all  []byte
}

func (s *screen) read(master *os.File) {
	buf := make([]byte, 1024)
	for {
		n, err := master.Read(buf)
		s.mu.Lock()
		s.text = append(s.text, buf[:n]...)
		s.all = append(s.all, buf[:n]...)
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (s *screen) clear() { s.mu.Lock(); s.text = nil; s.mu.Unlock() }

// asks is true if there is a new password prompt and the echo is off.
func (s *screen) asks(master *os.File) bool {
	s.mu.Lock()
	found := strings.Contains(strings.ToLower(string(s.text)), "password")
	s.mu.Unlock()
	if !found {
		return false
	}
	t, err := unix.IoctlGetTermios(int(master.Fd()), unix.TCGETS)
	return err == nil && t.Lflag&unix.ECHO == 0
}

func (s *screen) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(s.all)), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if last == "" || strings.Contains(strings.ToLower(last), "password:") {
		return errors.New("no root permission")
	}
	return fmt.Errorf("no root permission: %s", last)
}
