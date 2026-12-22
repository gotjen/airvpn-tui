package tunnel

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBootRefusesProgramOfUser(t *testing.T) {
	p := filepath.Join(t.TempDir(), "airvpn-tui")
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if onlyRootCanChange(p) == nil {
		t.Error("accepted a program in a directory of a user")
	}
	sh, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := onlyRootCanChange(sh); err != nil {
		t.Error(err)
	}
}
