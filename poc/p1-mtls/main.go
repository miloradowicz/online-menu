// Command p1mtls runs the P1 proof-of-concept TV listener (IMPLEMENTATION_PLAN.md §3, P1.1).
// It is the counterpart for the Android side (P1.2). Not production code.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	addr := flag.String("addr", ":8443", "TV listener address")
	hosts := flag.String("hosts", "localhost,127.0.0.1", "comma-separated hostnames and IP addresses for the server certificate")
	dir := flag.String("dir", "pki", "folder for the PoC CA and the TV records (kept out of Git)")
	heartbeat := flag.Duration("heartbeat", 30*time.Second, "SSE heartbeat interval")
	flag.Parse()

	if err := run(*addr, strings.Split(*hosts, ","), *dir, *heartbeat); err != nil {
		slog.Error("p1mtls", "err", err)
		os.Exit(1)
	}
}

func run(addr string, hosts []string, dir string, heartbeat time.Duration) error {
	now := time.Now()
	p, created, err := LoadOrCreatePKI(dir, now)
	if err != nil {
		return err
	}
	// The server certificate is issued afresh on every start; the TVs trust the root, not the leaf.
	serverCert, err := p.ServerCert(hosts, now.Add(-time.Hour), now.Add(2*year))
	if err != nil {
		return err
	}

	s := NewServer(p)
	s.heartbeat = heartbeat
	s.recordsFile = filepath.Join(dir, "records.json")
	if err := s.loadRecords(); err != nil {
		return err
	}

	rootSum := sha256.Sum256(p.Root.Cert.Raw)
	slog.Info("PoC CA ready", "new", created, "root", filepath.Join(dir, "root.pem"), "rootSHA256", hex.EncodeToString(rootSum[:]))
	slog.Info("TV listener starting", "addr", addr, "hosts", hosts, "heartbeat", heartbeat)

	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		TLSConfig:         s.TLSConfig(serverCert),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return srv.ListenAndServeTLS("", "")
}
