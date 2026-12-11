package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/miloradowicz/online-tv-menu/server/internal/adminapi"
	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/dbtest"
	"github.com/miloradowicz/online-tv-menu/server/internal/fakeidp"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki/pkitest"
)

const version = "2026.12.9-1"

// The sign-in's settings in the tests (SPEC §3.7). The GUI's origin only names the callback: the
// tests send the callback to the admin listener themselves.
const (
	testGUIOrigin = "http://localhost:8080"
	noIssuer      = "http://127.0.0.1:1" // nothing listens there; servers that don't sign in start anyway
)

// testTokenKey is the refresh-token key in the tests: bytes 0 to 31.
var testTokenKey = func() []byte {
	k := make([]byte, config.TokenKeySize)
	for i := range k {
		k[i] = byte(i)
	}
	return k
}()

// secrets returns a new secrets folder with a configuration file and a TV listener chain; its
// OpenID provider is nowhere.
func secrets(t *testing.T) string { return secretsFor(t, noIssuer) }

// secretsFor returns a new secrets folder whose configuration file names the OpenID provider at
// issuer, and a TV listener chain.
func secretsFor(t *testing.T, issuer string) string {
	t.Helper()
	dir := t.TempDir()
	file := `{"guiOrigin": "` + testGUIOrigin + `", "oidc": {"issuer": "` + issuer + `", "clientId": "` + fakeidp.TestClientID + `"}}`
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	c := pkitest.NewChain(t, pkitest.Options{})
	pkitest.Write(t, dir, pki.ListenerCertFile, pki.ListenerKeyFile, c.Listener.Key, c.Listener, c.Intermediate, c.Root)
	return dir
}

// secretFile returns the path of a new secret file named name holding value.
func secretFile(t *testing.T, name, value string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// passwordFile returns the path of a new secret file holding pw.
func passwordFile(t *testing.T, pw string) string { return secretFile(t, "db_password", pw) }

// testEnv returns a getenv for a server with a new database, a new secrets folder, and listeners on
// free ports of 127.0.0.1.
func testEnv(t *testing.T) func(string) string {
	t.Helper()
	url, pw := dbtest.New(t)
	return envFor(t, secrets(t), url, passwordFile(t, pw))
}

// envFor returns a getenv for a server with the secrets folder dir, the database at url and its
// password in pwFile, the fake provider's test client secret and the test token key.
func envFor(t *testing.T, dir, url, pwFile string) func(string) string {
	t.Helper()
	vars := map[string]string{
		config.EnvVersion: version, config.EnvSecretsDir: dir,
		config.EnvDatabaseURL: url, config.EnvDatabasePasswordFile: pwFile,
		config.EnvEntraClientSecretFile: secretFile(t, "entra_client_secret", fakeidp.TestClientSecret),
		config.EnvTokenKeyFile:          secretFile(t, "token_key", base64.StdEncoding.EncodeToString(testTokenKey)),
		config.EnvAdminAddr:             "127.0.0.1:0", config.EnvTVAddr: "127.0.0.1:0",
	}
	return func(name string) string { return vars[name] }
}

// startServer starts a server with a new database and serves it until the test ends. It returns the
// configuration, with the listeners' real addresses, and the server.
func startServer(t *testing.T) (config.Config, *server) {
	t.Helper()
	return startServerWith(t, testEnv(t))
}

// startServerWith starts a server with the configuration getenv gives and serves it until the test
// ends.
func startServerWith(t *testing.T, getenv func(string) string) (config.Config, *server) {
	t.Helper()
	cfg, err := config.Load(getenv)
	if err != nil {
		t.Fatal(err)
	}
	s, err := start(t.Context(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	cfg.AdminAddr, cfg.TVAddr = s.adminLn.Addr().String(), s.tvLn.Addr().String()

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve = %v after a stop, want nil", err)
			}
		case <-time.After(shutdownTimeout + time.Second):
			t.Error("the server didn't stop")
		}
	})
	return cfg, s
}

// get sends a GET to url and returns the status and the body.
func get(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// healthOf returns the status, the decoded answer and the raw body of the health endpoint at addr.
// The answer is decoded strictly: a name the definition doesn't have fails the test.
func healthOf(t *testing.T, addr string) (int, adminapi.Health, string) {
	t.Helper()
	status, body := get(t, http.DefaultClient, "http://"+addr+"/health")
	var h adminapi.Health
	if err := json.Unmarshal([]byte(body), &h, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("health answer %q doesn't match the definition: %v", body, err)
	}
	return status, h, body
}

func TestHealthEndpoint(t *testing.T) {
	cfg, _ := startServer(t)

	status, h, body := healthOf(t, cfg.AdminAddr)
	if status != http.StatusOK || !reflect.DeepEqual(h, adminapi.Health{Status: adminapi.HealthStatusOk, Version: version}) {
		t.Errorf("GET /health = %d %+v, want 200 ok with version %q", status, h, version)
	}
	if strings.Contains(body, "failing") {
		t.Errorf("GET /health = %s, want no failing list when everything answers", body)
	}

	resp, err := http.Post("http://"+cfg.AdminAddr+"/health", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /health = %d, want 405", resp.StatusCode)
	}
}

// TestHealthDatabaseDown checks that the health endpoint and the health check report a database that
// doesn't answer.
func TestHealthDatabaseDown(t *testing.T) {
	cfg, s := startServer(t)
	s.pool.Close() // from now on the database doesn't answer

	status, h, _ := healthOf(t, cfg.AdminAddr)
	want := adminapi.Health{
		Status: adminapi.HealthStatusUnavailable, Version: version,
		Failing: []adminapi.HealthFailing{adminapi.HealthFailingDatabase},
	}
	if status != http.StatusServiceUnavailable || !reflect.DeepEqual(h, want) {
		t.Errorf("GET /health = %d %+v, want 503 %+v", status, h, want)
	}
	err := healthcheck(t.Context(), cfg, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "database") {
		t.Errorf("healthcheck = %v, want an error naming the database", err)
	}
}

// TestListenersAreSeparate checks that admin routes don't exist on the TV listener (SPEC §3.5), and
// that the TV listener speaks TLS only.
func TestListenersAreSeparate(t *testing.T) {
	cfg, _ := startServer(t)
	tlsClient := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // only the routes are checked here
	}}

	if status, _ := get(t, tlsClient, "https://"+cfg.TVAddr+"/health"); status != http.StatusNotFound {
		t.Errorf("GET /health on the TV listener = %d, want 404", status)
	}
	if status, _ := get(t, tlsClient, "https://"+cfg.TVAddr+"/api/health"); status != http.StatusNotFound {
		t.Errorf("GET /api/health on the TV listener = %d, want 404", status)
	}
	if status, _ := get(t, http.DefaultClient, "http://"+cfg.TVAddr+"/health"); status != http.StatusBadRequest {
		t.Errorf("plain HTTP to the TV listener = %d, want 400 (TLS only)", status)
	}
}

func TestTVListenerSendsFullChain(t *testing.T) {
	cfg, _ := startServer(t)
	conn, err := tls.Dial("tcp", cfg.TVAddr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if n := len(conn.ConnectionState().PeerCertificates); n != 3 {
		t.Errorf("the TV listener sent %d certificates, want 3: listener, server intermediate, root (SPEC §9.1)", n)
	}
}

func TestHealthcheck(t *testing.T) {
	cfg, _ := startServer(t)
	var out bytes.Buffer
	if err := healthcheck(t.Context(), cfg, &out); err != nil {
		t.Fatalf("healthcheck: %v", err)
	}
	if out.String() != version+"\n" {
		t.Errorf("healthcheck printed %q, want the version %q", out.String(), version+"\n")
	}
}

func TestHealthcheckFails(t *testing.T) {
	t.Run("no server", func(t *testing.T) {
		cfg, err := config.Load(envFor(t, secrets(t), "postgres://otm@127.0.0.1:1/otm", passwordFile(t, "x")))
		if err != nil {
			t.Fatal(err)
		}
		cfg.AdminAddr = "127.0.0.1:1" // nothing listens there
		err = healthcheck(t.Context(), cfg, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "admin listener") {
			t.Errorf("healthcheck = %v, want an admin listener error", err)
		}
	})
	t.Run("another certificate on the TV listener", func(t *testing.T) {
		cfg, _ := startServer(t)
		cfg.SecretsDir = secrets(t) // a new chain the running server doesn't serve
		err := healthcheck(t.Context(), cfg, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "doesn't serve the certificate") {
			t.Errorf("healthcheck = %v, want a certificate error", err)
		}
	})
}

func TestLocal(t *testing.T) {
	for addr, want := range map[string]string{
		":8080":          "127.0.0.1:8080",
		"0.0.0.0:8080":   "127.0.0.1:8080",
		"[::]:8443":      "127.0.0.1:8443",
		"10.0.0.5:8443":  "10.0.0.5:8443",
		"localhost:8080": "localhost:8080",
	} {
		if got := local(addr); got != want {
			t.Errorf("local(%q) = %q, want %q", addr, got, want)
		}
	}
}

// logLines decodes the JSON lines written to out. Every line must be a JSON object with a time, a
// level and a message.
func logLines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		var line map[string]any
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("log line %q isn't JSON: %v", sc.Text(), err)
		}
		for _, key := range []string{"time", "level", "msg"} {
			if _, ok := line[key]; !ok {
				t.Errorf("log line %q has no %q", sc.Text(), key)
			}
		}
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

// TestRun checks the whole run: it starts, keeps running until stopped, then stops cleanly.
func TestRun(t *testing.T) {
	getenv := testEnv(t)
	ctx, stop := context.WithCancel(t.Context())
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- run(ctx, getenv, &out) }()

	select {
	case err := <-done:
		t.Fatalf("run returned before the server was stopped: %v", err)
	case <-time.After(time.Second):
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run = %v, want nil after a stop", err)
		}
	case <-time.After(shutdownTimeout + time.Second):
		t.Fatal("run didn't return after the server was stopped")
	}

	// A new database: the migrations are applied first.
	lines := logLines(t, &out)
	if len(lines) != 3 {
		t.Fatalf("got %d log lines, want 3 (migrated, started, stopped): %v", len(lines), lines)
	}
	if lines[0]["msg"] != "database migrated" || lines[0]["level"] != "INFO" || lines[0]["applied"] == nil {
		t.Errorf("log line 0 = %v, want INFO database migrated with the migrations applied", lines[0])
	}
	for i, msg := range []string{"server started", "server stopped"} {
		if line := lines[i+1]; line["msg"] != msg || line["level"] != "INFO" || line["version"] != version {
			t.Errorf("log line %d = %v, want INFO %q with version %q", i+1, line, msg, version)
		}
	}
	if lines[1]["admin"] == nil || lines[1]["tv"] == nil {
		t.Errorf("the start line %v doesn't give both listeners' addresses", lines[1])
	}
}

// TestRunRefuses checks that a server that can't start logs why and returns an error.
func TestRunRefuses(t *testing.T) {
	url, pw := dbtest.New(t)
	noChain := secrets(t)
	for _, f := range []string{pki.ListenerCertFile, pki.ListenerKeyFile} {
		if err := os.Remove(filepath.Join(noChain, f)); err != nil {
			t.Fatal(err)
		}
	}
	const wrongPassword = "wrong-Pa55word"
	tests := []struct {
		name   string
		getenv func(string) string
		wants  []string
	}{
		{"an empty environment", func(string) string { return "" }, []string{config.EnvVersion, config.EnvSecretsDir}},
		{"no certificate", envFor(t, noChain, url, passwordFile(t, pw)), []string{pki.ListenerCertFile}},
		{"no database there", envFor(t, secrets(t), "postgres://otm@127.0.0.1:1/otm", passwordFile(t, pw)), []string{"database"}},
		{"a wrong database password", envFor(t, secrets(t), url, passwordFile(t, wrongPassword)), []string{"database"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(t.Context(), tt.getenv, &out); err == nil {
				t.Fatal("run = nil, want an error")
			}
			lines := logLines(t, &out)
			if len(lines) != 1 || lines[0]["level"] != "ERROR" {
				t.Fatalf("log = %v, want one ERROR line", lines)
			}
			msg, _ := lines[0]["err"].(string)
			for _, want := range tt.wants {
				if !strings.Contains(msg, want) {
					t.Errorf("logged error %q doesn't name %q", msg, want)
				}
			}
			if strings.Contains(out.String(), wrongPassword) {
				t.Errorf("the log quotes the password: %s", out.String())
			}
		})
	}
}

// withEnv returns getenv with the variables in set changed.
func withEnv(getenv func(string) string, set map[string]string) func(string) string {
	return func(name string) string {
		if v, ok := set[name]; ok {
			return v
		}
		return getenv(name)
	}
}

// TestCommand checks the command line: no arguments runs the server, "healthcheck" the health check,
// anything else prints the usage and fails.
func TestCommand(t *testing.T) {
	t.Run("the server", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, stop) // once it runs: it starts, then stops cleanly
		var out bytes.Buffer
		if err := command(ctx, nil, testEnv(t), &out, io.Discard); err != nil {
			t.Fatalf("command() = %v, want a clean stop", err)
		}
		if !strings.Contains(out.String(), "server stopped") {
			t.Errorf("log %q, want a started and stopped server", out.String())
		}
	})
	t.Run("the health check", func(t *testing.T) {
		cfg, _ := startServer(t)
		// The running server's addresses and secrets folder: the check compares the certificate it
		// serves with the one in that folder.
		getenv := withEnv(testEnv(t), map[string]string{
			config.EnvAdminAddr: cfg.AdminAddr, config.EnvTVAddr: cfg.TVAddr, config.EnvSecretsDir: cfg.SecretsDir,
		})
		var out, errOut bytes.Buffer
		if err := command(t.Context(), []string{"healthcheck"}, getenv, &out, &errOut); err != nil {
			t.Fatalf("healthcheck = %v (stderr %q)", err, errOut.String())
		}
		if out.String() != version+"\n" || errOut.Len() != 0 {
			t.Errorf("stdout %q, stderr %q; want the version and nothing else", out.String(), errOut.String())
		}
	})
	t.Run("unknown arguments", func(t *testing.T) {
		for _, args := range [][]string{{"serve"}, {"healthcheck", "now"}, {"-v"}} {
			var errOut bytes.Buffer
			if err := command(t.Context(), args, func(string) string { return "" }, io.Discard, &errOut); err == nil {
				t.Errorf("command(%q) = nil, want an error", args)
			}
			if !strings.Contains(errOut.String(), "usage: server [healthcheck]") {
				t.Errorf("command(%q) printed %q, want the usage", args, errOut.String())
			}
		}
	})
}

// TestRunHealthcheckFails checks that a failed health check says why on stderr and prints nothing on
// stdout, which the deploy reads as the version.
func TestRunHealthcheckFails(t *testing.T) {
	tests := []struct {
		name   string
		getenv func(string) string
		want   string
	}{
		{"an invalid configuration", func(string) string { return "" }, config.EnvVersion},
		{"no server", withEnv(testEnv(t), map[string]string{config.EnvAdminAddr: "127.0.0.1:1"}), "admin listener"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if err := runHealthcheck(t.Context(), tt.getenv, &out, &errOut); err == nil {
				t.Fatal("runHealthcheck = nil, want an error")
			}
			if out.Len() != 0 || !strings.HasPrefix(errOut.String(), "unhealthy: ") || !strings.Contains(errOut.String(), tt.want) {
				t.Errorf("stdout %q, stderr %q; want nothing, then unhealthy naming %q", out.String(), errOut.String(), tt.want)
			}
		})
	}
}

// TestStartReleasesOnFailure checks that a start failing halfway (the TV listener's port is taken)
// says which listener and releases what it already opened: the admin port is free again.
func TestStartReleasesOnFailure(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminAddr := free.Addr().String()
	free.Close()

	cfg, err := config.Load(withEnv(testEnv(t), map[string]string{
		config.EnvAdminAddr: adminAddr, config.EnvTVAddr: taken.Addr().String(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(t.Context(), cfg, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "TV listener") {
		t.Fatalf("start = %v, want a TV listener error", err)
	}
	again, err := net.Listen("tcp", adminAddr)
	if err != nil {
		t.Fatalf("the admin port is still held after the failed start: %v", err)
	}
	again.Close()
}
