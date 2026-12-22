//go:build sudotest

// These tests need a user with the password "goodpw". dev/test-sudo.sh makes
// containers with sudo, sudo-rs and doas for them.
package elevate

import (
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "helper" {
		if err := Serve(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func answers(t *testing.T, list ...string) (Ask, *int) {
	n := 0
	return func(retry bool) ([]byte, bool) {
		if retry != (n > 0) {
			t.Errorf("request %d: retry = %v", n, retry)
		}
		if n >= len(list) {
			return nil, false
		}
		n++
		return []byte(list[n-1]), true
	}, &n
}

func TestCorrectPassword(t *testing.T) {
	ask, n := answers(t, "goodpw")
	h, err := StartWithPrompt(ask)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for range 2 { // One password is sufficient for many requests.
		if s, err := h.Status(); err != nil || s.Up {
			t.Fatal(s, err)
		}
	}
	if *n != 1 {
		t.Errorf("%d password requests", *n)
	}
	if err := h.AddScope("x"); err == nil || err.Error() != "the VPN is off" {
		t.Errorf("error did not come back: %v", err)
	}
}

func TestCancel(t *testing.T) {
	ask, _ := answers(t)
	if _, err := StartWithPrompt(ask); !errors.Is(err, ErrCancelled) {
		t.Fatal(err)
	}
}

func TestWrongPassword(t *testing.T) {
	if os.Getenv("TOOL") == "doas" { // doas asks only one time.
		ask, _ := answers(t, "bad")
		_, err := StartWithPrompt(ask)
		t.Log(err)
		if err == nil || errors.Is(err, ErrCancelled) {
			t.Fatal(err)
		}
		return
	}
	ask, n := answers(t, "bad", "goodpw")
	h, err := StartWithPrompt(ask)
	if err != nil || *n != 2 {
		t.Fatal(*n, err)
	}
	h.Close()
	ask, _ = answers(t, "bad", "bad", "bad")
	_, err = StartWithPrompt(ask)
	t.Log(err)
	if err == nil || errors.Is(err, ErrCancelled) {
		t.Fatal(err)
	}
}
