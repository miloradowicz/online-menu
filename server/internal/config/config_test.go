package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	version  = "2026.12.9-1"
	dbURL    = "postgres://otm@db:5432/otm"
	password = "s3cret-Pa55"
)

// writeFile writes content into a new file named name in a new folder and returns its path.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// secretsDir returns a new secrets folder holding content as the configuration file.
func secretsDir(t *testing.T, content string) string {
	t.Helper()
	return filepath.Dir(writeFile(t, FileName, content))
}

// env returns a getenv that sees only vars.
func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// validEnv returns the environment of a valid configuration with the secrets folder dir and a
// password file holding password, changed by the pairs of names and values in changes ("" removes a
// variable).
func validEnv(t *testing.T, dir string, changes ...string) func(string) string {
	t.Helper()
	vars := map[string]string{
		EnvVersion: version, EnvSecretsDir: dir, EnvDatabaseURL: dbURL,
		EnvDatabasePasswordFile: writeFile(t, "db_password", password+"\n"),
	}
	for i := 0; i+1 < len(changes); i += 2 {
		if changes[i+1] == "" {
			delete(vars, changes[i])
		} else {
			vars[changes[i]] = changes[i+1]
		}
	}
	return env(vars)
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
			got, err := Load(validEnv(t, dir))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			want := Config{
				Version: version, SecretsDir: dir, AdminAddr: ":8080", TVAddr: ":8443",
				DatabaseURL: dbURL, DatabasePassword: password, Limits: tt.want,
			}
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
	got, err := Load(validEnv(t, secretsDir(t, `{}`), EnvVersion, " "+version+"\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Version != version {
		t.Errorf("Version = %q, want %q", got.Version, version)
	}
}

func TestLoadAddresses(t *testing.T) {
	got, err := Load(validEnv(t, secretsDir(t, `{}`), EnvAdminAddr, "127.0.0.1:9080", EnvTVAddr, ":0"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.AdminAddr != "127.0.0.1:9080" || got.TVAddr != ":0" {
		t.Errorf("addresses = %q, %q, want %q, %q", got.AdminAddr, got.TVAddr, "127.0.0.1:9080", ":0")
	}
}

// TestSecretFile checks how a secret file is read: only one line break at its end is dropped.
func TestSecretFile(t *testing.T) {
	for content, want := range map[string]string{
		password:                   password,
		password + "\n":            password,
		password + "\r\n":          password,
		password + "\n\n":          password + "\n",
		" " + password + " ":       " " + password + " ",
		"line one\nline two\n":     "line one\nline two",
		"\t" + password + "\t\r\n": "\t" + password + "\t",
	} {
		got, err := Load(validEnv(t, secretsDir(t, `{}`), EnvDatabasePasswordFile, writeFile(t, "pw", content)))
		if err != nil {
			t.Fatalf("Load with %q: %v", content, err)
		}
		if got.DatabasePassword.Reveal() != want {
			t.Errorf("a file holding %q gives %q, want %q", content, got.DatabasePassword.Reveal(), want)
		}
	}
}

// TestSecretHidden checks that the password doesn't show when a configuration is printed or logged.
func TestSecretHidden(t *testing.T) {
	cfg, err := Load(validEnv(t, secretsDir(t, `{}`)))
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("config", "cfg", cfg, "password", cfg.DatabasePassword)
	for _, out := range []string{
		fmt.Sprint(cfg), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg),
		fmt.Sprintf("%s", cfg.DatabasePassword), logged.String(),
	} {
		if strings.Contains(out, password) {
			t.Errorf("the password shows in %q", out)
		}
	}
	if cfg.DatabasePassword.Reveal() != password {
		t.Errorf("Reveal = %q, want the password", cfg.DatabasePassword.Reveal())
	}
}

// TestLoadRejectsEnvironment checks the environment's settings. Every problem is reported at once.
func TestLoadRejectsEnvironment(t *testing.T) {
	validDir := secretsDir(t, `{}`)
	brokenDir := secretsDir(t, `{"limitsPerAddress": {"openPendingStreams": 0}}`)
	tests := []struct {
		name   string
		getenv func(string) string
		wants  []string // each must be in the error
	}{
		{"no version", validEnv(t, validDir, EnvVersion, ""), []string{"OTM_VERSION is not set"}},
		{"a blank version", validEnv(t, validDir, EnvVersion, " \t"), []string{"OTM_VERSION is not set"}},
		{"no secrets folder", validEnv(t, validDir, EnvSecretsDir, ""), []string{"OTM_SECRETS_DIR is not set"}},
		{
			"a relative secrets folder", validEnv(t, validDir, EnvSecretsDir, "secrets"),
			[]string{`OTM_SECRETS_DIR must be an absolute path, not "secrets"`},
		},
		{
			"nothing set", env(map[string]string{}),
			[]string{"OTM_VERSION is not set", "OTM_SECRETS_DIR is not set", "OTM_DATABASE_URL: is not set", "OTM_DATABASE_PASSWORD_FILE is not set"},
		},
		{
			"an admin address without a port", validEnv(t, validDir, EnvAdminAddr, "localhost"),
			[]string{`OTM_ADMIN_ADDR: "localhost" is not a listener address`},
		},
		{
			"a TV address with a bad port", validEnv(t, validDir, EnvTVAddr, ":http"),
			[]string{`OTM_TV_ADDR: ":http" has no valid port number`},
		},
		{
			"a port out of range", validEnv(t, validDir, EnvTVAddr, ":70000"),
			[]string{`OTM_TV_ADDR: ":70000" has no valid port number`},
		},
		{
			"both listeners on one address", validEnv(t, validDir, EnvAdminAddr, ":8443"),
			[]string{`OTM_ADMIN_ADDR and OTM_TV_ADDR must differ, both are ":8443"`},
		},
		{"no database URL", validEnv(t, validDir, EnvDatabaseURL, ""), []string{"OTM_DATABASE_URL: is not set"}},
		{"another scheme", validEnv(t, validDir, EnvDatabaseURL, "mysql://otm@db/otm"), []string{"OTM_DATABASE_URL: must be a URL like"}},
		{"no user", validEnv(t, validDir, EnvDatabaseURL, "postgres://db:5432/otm"), []string{"OTM_DATABASE_URL: must be a URL like"}},
		{"no database name", validEnv(t, validDir, EnvDatabaseURL, "postgres://otm@db:5432/"), []string{"OTM_DATABASE_URL: must be a URL like"}},
		{"not a URL", validEnv(t, validDir, EnvDatabaseURL, "host=db user=otm"), []string{"OTM_DATABASE_URL: must be a URL like"}},
		{"no password file", validEnv(t, validDir, EnvDatabasePasswordFile, ""), []string{"OTM_DATABASE_PASSWORD_FILE is not set"}},
		{
			"a relative password file", validEnv(t, validDir, EnvDatabasePasswordFile, "db_password"),
			[]string{`OTM_DATABASE_PASSWORD_FILE must be an absolute path, not "db_password"`},
		},
		{
			"a missing password file", validEnv(t, validDir, EnvDatabasePasswordFile, filepath.Join(t.TempDir(), "none")),
			[]string{"OTM_DATABASE_PASSWORD_FILE: ", "none"},
		},
		{
			"an empty password file", validEnv(t, validDir, EnvDatabasePasswordFile, writeFile(t, "pw", "\n")),
			[]string{"OTM_DATABASE_PASSWORD_FILE: ", "is empty"},
		},
		{
			"no version and a broken file", validEnv(t, brokenDir, EnvVersion, ""),
			[]string{"OTM_VERSION is not set", "openPendingStreams must be at least 1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Load(tt.getenv)
			checkRejected(t, got, err, tt.wants)
		})
	}
}

// TestLoadRejectsPasswordInURL checks that a password in the database URL is refused without being
// quoted in the error.
func TestLoadRejectsPasswordInURL(t *testing.T) {
	got, err := Load(validEnv(t, secretsDir(t, `{}`), EnvDatabaseURL, "postgres://otm:"+password+"@db:5432/otm"))
	checkRejected(t, got, err, []string{"OTM_DATABASE_URL: must not hold the password"})
	if err != nil && strings.Contains(err.Error(), password) {
		t.Errorf("the error %q quotes the password", err)
	}
}

// TestLoadRejectsFile checks the configuration file. Errors of the JSON decoder are matched loosely
// (the file's path and the offending name), since their wording belongs to Go's standard library.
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
		{"a password, which belongs in a secret file", `{"database": {"password": "x"}}`, []string{`"database"`}},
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
			got, err := Load(validEnv(t, dir))
			checkRejected(t, got, err, append(tt.wants, filepath.Join(dir, FileName)))
		})
	}
}

// TestLoadRejectsFileQuotesNoText checks that a broken configuration file's error doesn't quote text
// from it, e.g. a password put there by mistake.
func TestLoadRejectsFileQuotesNoText(t *testing.T) {
	for _, file := range []string{
		`{"database": {"password": "` + password + `"}}`,
		`{"limitsPerAddress": {"openPendingStreams": "` + password + `"}}`,
		`{"x": "` + password + `}`,
	} {
		_, err := Load(validEnv(t, secretsDir(t, file)))
		if err == nil {
			t.Errorf("Load accepted %q", file)
		} else if strings.Contains(err.Error(), password) {
			t.Errorf("the error %q quotes the password", err)
		}
	}
}

func TestLoadRejectsMissingFile(t *testing.T) {
	dir := t.TempDir()
	got, err := Load(validEnv(t, dir))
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
