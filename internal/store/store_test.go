package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalando/go-keyring"
)

func open(t *testing.T) *Store {
	t.Helper()
	d := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", d)
	t.Setenv("XDG_CACHE_HOME", d)
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestKeyringFirst(t *testing.T) {
	keyring.MockInit()
	s := open(t)
	if err := s.SetAPIKey("k"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.secretFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the secret is also in a file")
	}
	if k, err := s.APIKey(); k != "k" || err != nil {
		t.Fatal(k, err)
	}
}

func TestFileFallbackIsPrivate(t *testing.T) {
	keyring.MockInitWithError(errors.New("no service"))
	s := open(t)
	if _, err := s.APIKey(); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.SetAPIKey("k"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(s.secretFile())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi, err)
	}
	if k, _ := s.APIKey(); k != "k" {
		t.Fatal(k)
	}
}

func TestReadOldKey(t *testing.T) {
	for _, text := range []string{"AIRVPN_API_KEY=abc\n", "# c\nexport AIRVPN_API_KEY=\"abc\"\n", "abc\n"} {
		p := filepath.Join(t.TempDir(), "k")
		os.WriteFile(p, []byte(text), 0o600)
		if k, err := ReadOldKey(p); k != "abc" || err != nil {
			t.Errorf("%q: %q %v", text, k, err)
		}
	}
}

func TestInvalidPortFallsBack(t *testing.T) {
	keyring.MockInit()
	s := open(t)
	o, _ := s.Options()
	o.Entry, o.Port = 1, 443
	s.SetOptions(o)
	if o, err := s.Options(); err != nil || o.Port != 1637 {
		t.Fatal(o, err)
	}
}
