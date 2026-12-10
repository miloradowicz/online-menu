package fakeidp

import (
	"net/http/httptest"
)

// T is the part of testing.TB that Start uses.
type T interface {
	Helper()
	Fatal(args ...any)
	Cleanup(func())
}

// Test client registration that Start uses unless cfg says otherwise.
const (
	TestClientID     = "test-client"
	TestClientSecret = "test-secret"
)

// Start runs a provider on a local test server until the test ends. cfg's Issuer is the server's
// address; an empty ClientID or ClientSecret gets the test values.
func Start(t T, cfg Config) *Provider {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	cfg.Issuer = "http://" + srv.Listener.Addr().String()
	if cfg.ClientID == "" {
		cfg.ClientID = TestClientID
	}
	if cfg.ClientSecret == "" {
		cfg.ClientSecret = TestClientSecret
	}
	p, err := New(cfg)
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	srv.Config.Handler = p
	srv.Start()
	t.Cleanup(srv.Close)
	return p
}
