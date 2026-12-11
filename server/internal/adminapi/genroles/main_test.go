package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	code, err := generate([]byte(`
paths:
  /api/franchises/{id}:
    parameters:
      - { name: id, in: path }
    summary: not an operation
    delete: { operationId: deleteFranchise, x-role: admin }
    patch: { operationId: updateFranchise, x-role: manager }
  /api/tvs/{id}:
    get: { operationId: getTvById, x-role: manager }
  /health:
    get: { operationId: getHealth, x-role: none }
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"DeleteFranchise": OperationRoleAdmin,   // DELETE /api/franchises/{id}`,
		`"GetHealth":       OperationRoleNone,    // GET /health`,
		`"GetTvById":       OperationRoleManager, // GET /api/tvs/{id}`, // as oapi-codegen names it
		`"UpdateFranchise": OperationRoleManager, // PATCH /api/franchises/{id}`,
	} {
		if !strings.Contains(string(code), want) {
			t.Errorf("no line %q in:\n%s", want, code)
		}
	}
	if i, j := strings.Index(string(code), "DeleteFranchise"), strings.Index(string(code), "UpdateFranchise"); i > j {
		t.Error("the operations aren't sorted by name")
	}
}

func TestGenerateRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ def, want string }{
		"no role":         {"paths:\n  /a:\n    get: { operationId: a }\n", `GET /a: x-role is ""`},
		"unknown role":    {"paths:\n  /a:\n    post: { operationId: a, x-role: Admin }\n", `POST /a: x-role is "Admin"`},
		"no operationId":  {"paths:\n  /a:\n    get: { x-role: none }\n", "GET /a: no operationId"},
		"bad operation":   {"paths:\n  /a:\n    get: [1]\n", "GET /a:"},
		"no operations":   {"paths: {}\n", "no operations"},
		"not YAML":        {"paths: [", "yaml"},
		"every error too": {"paths:\n  /a:\n    get: { operationId: a }\n  /b:\n    put: { operationId: b }\n", "PUT /b"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := generate([]byte(tc.def))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// TestDefinition checks the real definition generates, as go generate runs it, into the file
// committed next to it.
func TestDefinition(t *testing.T) {
	out := filepath.Join(t.TempDir(), "roles.gen.go")
	if err := run("../../../../api/admin.yaml", out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile("../roles.gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(committed) {
		t.Error("roles.gen.go is out of date: run go generate ./...")
	}
	if err := run("no-such-file.yaml", out); err == nil {
		t.Error("a missing definition was accepted")
	}
}
