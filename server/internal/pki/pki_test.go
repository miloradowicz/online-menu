package pki_test

import (
	"crypto/x509"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki/pkitest"
)

func TestLoadListener(t *testing.T) {
	dir := t.TempDir()
	c := pkitest.NewChain(t, pkitest.Options{})
	pkitest.Write(t, dir, pki.ListenerCertFile, pki.ListenerKeyFile, c.Listener.Key, c.Listener, c.Intermediate, c.Root)

	got, err := pki.LoadListener(dir)
	if err != nil {
		t.Fatalf("LoadListener: %v", err)
	}
	if len(got.Certificate) != 3 {
		t.Fatalf("got %d certificates, want the full chain of 3 (the TV listener sends it whole, SPEC §9.1)", len(got.Certificate))
	}
}

func TestLoadListenerRejects(t *testing.T) {
	good := pkitest.NewChain(t, pkitest.Options{})
	other := pkitest.NewChain(t, pkitest.Options{})
	clientOnly := pkitest.NewChain(t, pkitest.Options{IntermediateUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	bothUsages := pkitest.NewChain(t, pkitest.Options{IntermediateUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}})
	noPathLen := pkitest.NewChain(t, pkitest.Options{IntermediateNoPathLen: true})

	tests := []struct {
		name  string
		chain pkitest.Chain // its listener key is written
		certs func(c pkitest.Chain) []pkitest.Cert
		want  string
	}{
		{"only the listener", good, func(c pkitest.Chain) []pkitest.Cert { return []pkitest.Cert{c.Listener} }, "exactly three certificates"},
		{"no root", good, func(c pkitest.Chain) []pkitest.Cert { return []pkitest.Cert{c.Listener, c.Intermediate} }, "exactly three certificates"},
		{"four certificates", good, func(c pkitest.Chain) []pkitest.Cert {
			return []pkitest.Cert{c.Listener, c.Intermediate, c.Root, c.Root}
		}, "exactly three certificates"},
		{"intermediate and root swapped", good, func(c pkitest.Chain) []pkitest.Cert { return []pkitest.Cert{c.Listener, c.Root, c.Intermediate} }, "certificate 3 isn't a self-signed root CA"},
		{"another CA's root", good, func(c pkitest.Chain) []pkitest.Cert { return []pkitest.Cert{c.Listener, c.Intermediate, other.Root} }, "certificate 2 isn't signed by the root"},
		{"another CA's intermediate", good, func(c pkitest.Chain) []pkitest.Cert {
			return []pkitest.Cert{c.Listener, other.Intermediate, other.Root}
		}, "certificate 1 (TV listener) isn't signed by the server intermediate"},
		{"a client-auth intermediate", clientOnly, func(c pkitest.Chain) []pkitest.Cert { return []pkitest.Cert{c.Listener, c.Intermediate, c.Root} }, "server authentication only"},
		{"an intermediate for both", bothUsages, func(c pkitest.Chain) []pkitest.Cert { return []pkitest.Cert{c.Listener, c.Intermediate, c.Root} }, "server authentication only"},
		{"no pathLen=0", noPathLen, func(c pkitest.Chain) []pkitest.Cert { return []pkitest.Cert{c.Listener, c.Intermediate, c.Root} }, "pathLen=0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			pkitest.Write(t, dir, pki.ListenerCertFile, pki.ListenerKeyFile, tt.chain.Listener.Key, tt.certs(tt.chain)...)
			_, err := pki.LoadListener(dir)
			checkErr(t, err, tt.want, filepath.Join(dir, pki.ListenerCertFile))
		})
	}

	t.Run("a key that doesn't match", func(t *testing.T) {
		dir := t.TempDir()
		pkitest.Write(t, dir, pki.ListenerCertFile, pki.ListenerKeyFile, other.Listener.Key, good.Listener, good.Intermediate, good.Root)
		_, err := pki.LoadListener(dir)
		checkErr(t, err, "private key does not match", filepath.Join(dir, pki.ListenerCertFile))
	})
	t.Run("missing files", func(t *testing.T) {
		dir := t.TempDir()
		_, err := pki.LoadListener(dir)
		checkErr(t, err, pki.ListenerCertFile, dir)
	})
}

func checkErr(t *testing.T, err error, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("LoadListener = nil error, want one")
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't contain %q", err, want)
		}
	}
}
