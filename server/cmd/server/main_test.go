package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki/pkitest"
)

const version = "2026.12.9-1"

// secrets returns a new secrets folder with a valid configuration file and a TV listener chain.
func secrets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := pkitest.NewChain(t, pkitest.Options{})
	pkitest.Write(t, dir, pki.ListenerCertFile, pki.ListenerKeyFile, c.Listener.Key, c.Listener, c.Intermediate, c.Root)
	return dir
}

// testEnv returns a getenv for a server with the given secrets folder, on free ports of 127.0.0.1.
func testEnv(dir string) func(string) string {
	vars := map[string]string{
		config.EnvVersion: version, config.EnvSecretsDir: dir,
		config.EnvAdminAddr: "127.0.0.1:0", config.EnvTVAddr: "127.0.0.1:0",
	}
	return func(name string) string { return vars[name] }
}

// startServer starts a server and serves it until the test ends. It returns the configuration with
// the listeners' real addresses.
func startServer(t *testing.T, dir string) config.Config {
	t.Helper()
	cfg, err := config.Load(testEnv(dir))
	if err != nil {
		t.Fatal(err)
	}
	s, err := start(cfg, slog.New(slog.DiscardHandler))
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
	return cfg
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

func TestHealthEndpoint(t *testing.T) {
	cfg := startServer(t, secrets(t))

	status, body := get(t, http.DefaultClient, "http://"+cfg.AdminAddr+"/health")
	if status != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200", status)
	}
	var h health
	if err := json.Unmarshal([]byte(body), &h); err != nil {
		t.Fatalf("health answer %q isn't JSON: %v", body, err)
	}
	if h != (health{Status: "ok", Version: version}) {
		t.Errorf("health = %+v, want ok with version %q", h, version)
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

// TestListenersAreSeparate checks that admin routes don't exist on the TV listener (SPEC §3.5), and
// that the TV listener speaks TLS only.
func TestListenersAreSeparate(t *testing.T) {
	cfg := startServer(t, secrets(t))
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
	cfg := startServer(t, secrets(t))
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
	dir := secrets(t)
	cfg := startServer(t, dir)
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
		cfg, err := config.Load(testEnv(secrets(t)))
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
		cfg := startServer(t, secrets(t))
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
	ctx, stop := context.WithCancel(t.Context())
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- run(ctx, testEnv(secrets(t)), &out) }()

	select {
	case err := <-done:
		t.Fatalf("run returned before the server was stopped: %v", err)
	case <-time.After(200 * time.Millisecond):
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

	lines := logLines(t, &out)
	if len(lines) != 2 {
		t.Fatalf("got %d log lines, want 2 (started, stopped): %v", len(lines), lines)
	}
	for i, msg := range []string{"server started", "server stopped"} {
		if lines[i]["msg"] != msg || lines[i]["level"] != "INFO" || lines[i]["version"] != version {
			t.Errorf("log line %d = %v, want INFO %q with version %q", i, lines[i], msg, version)
		}
	}
	if lines[0]["admin"] == nil || lines[0]["tv"] == nil {
		t.Errorf("the start line %v doesn't give both listeners' addresses", lines[0])
	}
}

// TestRunRefuses checks that a server that can't start logs why and returns an error.
func TestRunRefuses(t *testing.T) {
	noChain := t.TempDir()
	if err := os.WriteFile(filepath.Join(noChain, config.FileName), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		getenv func(string) string
		wants  []string
	}{
		{"an empty environment", func(string) string { return "" }, []string{config.EnvVersion, config.EnvSecretsDir}},
		{"no certificate", testEnv(noChain), []string{pki.ListenerCertFile}},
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
		})
	}
}
