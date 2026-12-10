package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miloradowicz/online-tv-menu/server/internal/fakeidp"
)

func TestRunRefuses(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for name, args := range map[string][]string{
		"no secret file":   {},
		"missing file":     {"-client-secret-file", missing},
		"unknown flag":     {"-colour", "red"},
		"issuer not a URL": {"-client-secret-file", secretFile(t), "-issuer", "localhost:8081"},
	} {
		if err := run(args); err == nil {
			t.Errorf("%s: run(%q) started", name, args)
		}
	}
}

func secretFile(t *testing.T) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(f, []byte("s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestDevUsers checks the accounts cover every role combination of SPEC §4.1, with distinct IDs.
func TestDevUsers(t *testing.T) {
	seen := map[string]bool{}
	var admin, manager, both, none bool
	for _, u := range devUsers {
		if seen[u.ID] {
			t.Errorf("ID %s used twice", u.ID)
		}
		seen[u.ID] = true
		switch len(u.Roles) {
		case 0:
			none = true
		case 2:
			both = true
		case 1:
			admin = admin || u.Roles[0] == fakeidp.RoleAdmin
			manager = manager || u.Roles[0] == fakeidp.RoleMenuManager
		}
	}
	if !admin || !manager || !both || !none {
		t.Errorf("accounts: admin %v, manager %v, both %v, none %v; want all", admin, manager, both, none)
	}
}
