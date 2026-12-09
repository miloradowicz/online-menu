package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const version = "2026.12.9-1"

// secretsDir returns a new secrets folder holding content as the configuration file.
func secretsDir(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// env returns a getenv that sees only vars.
func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestLoad(t *testing.T) {
	tests := []struct {
		name string
		file string
		want Limits
	}{
		{"an empty object: every default", `{}`, defaultLimits},
		{"empty limits", `{"limitsPerAddress": {}}`, defaultLimits},
		{"null means left out", `{"limitsPerAddress": {"openPendingStreams": null}}`, defaultLimits},
		{"whitespace around the object", "\n  {}  \n", defaultLimits},
		{
			"every limit set",
			`{"limitsPerAddress": {"registrationRequestsPerMinute": 300, "openPendingStreams": 250, "timeRequestsPerMinute": 900}}`,
			Limits{RegistrationRequestsPerMinute: 300, OpenPendingStreams: 250, TimeRequestsPerMinute: 900},
		},
		{
			"one limit set, the others default",
			`{"limitsPerAddress": {"openPendingStreams": 1}}`,
			Limits{RegistrationRequestsPerMinute: 20, OpenPendingStreams: 1, TimeRequestsPerMinute: 60},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := secretsDir(t, tt.file)
			got, err := Load(env(map[string]string{EnvVersion: version, EnvSecretsDir: dir}))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			want := Config{Version: version, SecretsDir: dir, AdminAddr: ":8080", TVAddr: ":8443", Limits: tt.want}
			if got != want {
				t.Errorf("Load = %+v, want %+v", got, want)
			}
		})
	}
}

func TestDefaultLimits(t *testing.T) {
	// SPEC §9.2: 20 registration requests per minute, 20 open pending streams, 60 time requests per
	// minute, per network address.
	want := Limits{RegistrationRequestsPerMinute: 20, OpenPendingStreams: 20, TimeRequestsPerMinute: 60}
	if defaultLimits != want {
		t.Errorf("defaultLimits = %+v, want %+v", defaultLimits, want)
	}
}

func TestLoadTrimsVersion(t *testing.T) {
	dir := secretsDir(t, `{}`)
	got, err := Load(env(map[string]string{EnvVersion: " " + version + "\n", EnvSecretsDir: dir}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Version != version {
		t.Errorf("Version = %q, want %q", got.Version, version)
	}
}

func TestLoadAddresses(t *testing.T) {
	dir := secretsDir(t, `{}`)
	got, err := Load(env(map[string]string{
		EnvVersion: version, EnvSecretsDir: dir, EnvAdminAddr: "127.0.0.1:9080", EnvTVAddr: ":0",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.AdminAddr != "127.0.0.1:9080" || got.TVAddr != ":0" {
		t.Errorf("addresses = %q, %q, want %q, %q", got.AdminAddr, got.TVAddr, "127.0.0.1:9080", ":0")
	}
}

// TestLoadRejectsEnvironment checks the environment's settings. Every problem is reported at once.
func TestLoadRejectsEnvironment(t *testing.T) {
	validDir := secretsDir(t, `{}`)
	brokenDir := secretsDir(t, `{"limitsPerAddress": {"openPendingStreams": 0}}`)
	tests := []struct {
		name  string
		vars  map[string]string
		wants []string // each must be in the error
	}{
		{"no version", map[string]string{EnvSecretsDir: validDir}, []string{"OTM_VERSION is not set"}},
		{"a blank version", map[string]string{EnvVersion: " \t", EnvSecretsDir: validDir}, []string{"OTM_VERSION is not set"}},
		{"no secrets folder", map[string]string{EnvVersion: version}, []string{"OTM_SECRETS_DIR is not set"}},
		{
			"a relative secrets folder",
			map[string]string{EnvVersion: version, EnvSecretsDir: "secrets"},
			[]string{`OTM_SECRETS_DIR must be an absolute path, not "secrets"`},
		},
		{"nothing set", map[string]string{}, []string{"OTM_VERSION is not set", "OTM_SECRETS_DIR is not set"}},
		{
			"an admin address without a port",
			map[string]string{EnvVersion: version, EnvSecretsDir: validDir, EnvAdminAddr: "localhost"},
			[]string{`OTM_ADMIN_ADDR: "localhost" is not a listener address`},
		},
		{
			"a TV address with a bad port",
			map[string]string{EnvVersion: version, EnvSecretsDir: validDir, EnvTVAddr: ":http"},
			[]string{`OTM_TV_ADDR: ":http" has no valid port number`},
		},
		{
			"a port out of range",
			map[string]string{EnvVersion: version, EnvSecretsDir: validDir, EnvTVAddr: ":70000"},
			[]string{`OTM_TV_ADDR: ":70000" has no valid port number`},
		},
		{
			"both listeners on one address",
			map[string]string{EnvVersion: version, EnvSecretsDir: validDir, EnvAdminAddr: ":8443"},
			[]string{`OTM_ADMIN_ADDR and OTM_TV_ADDR must differ, both are ":8443"`},
		},
		{
			"no version and a broken file",
			map[string]string{EnvSecretsDir: brokenDir},
			[]string{"OTM_VERSION is not set", "openPendingStreams must be at least 1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Load(env(tt.vars))
			checkRejected(t, got, err, tt.wants)
		})
	}
}

// TestLoadRejectsFile checks the file. Errors of the JSON decoder are matched loosely (the file's
// path and the offending name), since their wording belongs to Go's standard library.
func TestLoadRejectsFile(t *testing.T) {
	tests := []struct {
		name  string
		file  string
		wants []string // each must be in the error, besides the file's path
	}{
		{"empty", ``, []string{"is empty"}},
		{"only whitespace", " \n\t", []string{"is empty"}},
		{"null", `null`, []string{"must hold a JSON object"}},
		{"an array", `[]`, nil},
		{"cut short", `{"limitsPerAddress": {`, nil},
		{"two objects", `{} {}`, nil},
		{"an unknown name", `{"limits": {}}`, []string{`"limits"`}},
		{"a name in the wrong case", `{"LimitsPerAddress": {}}`, []string{`"LimitsPerAddress"`}},
		{"a misspelt limit", `{"limitsPerAddress": {"openPendingStream": 5}}`, []string{`"openPendingStream"`}},
		{"a repeated name", `{"limitsPerAddress": {"openPendingStreams": 5, "openPendingStreams": 6}}`, []string{`"openPendingStreams"`}},
		{"a limit as text", `{"limitsPerAddress": {"openPendingStreams": "5"}}`, []string{"openPendingStreams"}},
		{"a fractional limit", `{"limitsPerAddress": {"openPendingStreams": 2.5}}`, []string{"openPendingStreams"}},
		{"a zero limit", `{"limitsPerAddress": {"openPendingStreams": 0}}`, []string{"limitsPerAddress.openPendingStreams must be at least 1, not 0"}},
		{"a negative limit", `{"limitsPerAddress": {"timeRequestsPerMinute": -5}}`, []string{"limitsPerAddress.timeRequestsPerMinute must be at least 1, not -5"}},
		{
			"two wrong limits",
			`{"limitsPerAddress": {"registrationRequestsPerMinute": 0, "timeRequestsPerMinute": 0}}`,
			[]string{"registrationRequestsPerMinute must be at least 1", "timeRequestsPerMinute must be at least 1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := secretsDir(t, tt.file)
			got, err := Load(env(map[string]string{EnvVersion: version, EnvSecretsDir: dir}))
			checkRejected(t, got, err, append(tt.wants, filepath.Join(dir, FileName)))
		})
	}
}

func TestLoadRejectsMissingFile(t *testing.T) {
	dir := t.TempDir()
	got, err := Load(env(map[string]string{EnvVersion: version, EnvSecretsDir: dir}))
	checkRejected(t, got, err, []string{filepath.Join(dir, FileName)})
}

// checkRejected checks that Load failed with an error containing every one of wants, and returned
// no configuration.
func checkRejected(t *testing.T, got Config, err error, wants []string) {
	t.Helper()
	if err == nil {
		t.Fatalf("Load = %+v, want an error", got)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't contain %q", err, want)
		}
	}
	if got != (Config{}) {
		t.Errorf("Load returned %+v with its error, want an empty Config", got)
	}
}
