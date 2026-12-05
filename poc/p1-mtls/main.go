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

type options struct {
	addr         string
	hosts        []string
	dir          string
	heartbeat    time.Duration
	chain        string
	leafStart    time.Duration
	leafValidity time.Duration
	apk          string
	logFile      string
	status       time.Duration
}

func main() {
	var o options
	var hosts string
	flag.StringVar(&o.addr, "addr", ":8443", "TV listener address")
	flag.StringVar(&hosts, "hosts", "localhost,127.0.0.1", "comma-separated hostnames and IP addresses for the server certificate")
	flag.StringVar(&o.dir, "dir", "pki", "folder for the PoC CA, TV records and reports (kept out of Git)")
	flag.DurationVar(&o.heartbeat, "heartbeat", 30*time.Second, "SSE heartbeat interval")
	// For P1.2's server-certificate checks:
	flag.StringVar(&o.chain, "chain", "normal", "server chain: normal | tv-intermediate | four")
	flag.DurationVar(&o.leafStart, "leaf-start", -time.Hour, "server certificate 'not before', relative to now (e.g. 720h = 30 days ahead)")
	flag.DurationVar(&o.leafValidity, "leaf-validity", 2*year, "server certificate validity from 'not before' (e.g. -1h with -leaf-start -2h = expired)")
	flag.StringVar(&o.apk, "apk", filepath.Join("..", "p1-tv", "build", "outputs", "apk", "debug", "p1-tv-debug.apk"), "APK served at /poc/apk for the app's self-update")
	flag.StringVar(&o.logFile, "log", "", "log file, appended to (default <dir>/logs/server.log)")
	flag.DurationVar(&o.status, "status", 10*time.Minute, "interval of the status line per TV")
	flag.Parse()
	o.hosts = strings.Split(hosts, ",")
	if o.logFile == "" {
		o.logFile = filepath.Join(o.dir, "logs", "server.log")
	}

	if err := run(o); err != nil {
		slog.Error("p1mtls", "err", err)
		os.Exit(1)
	}
}

func run(o options) error {
	logFile, err := setupLog(o.logFile)
	if err != nil {
		return err
	}
	defer logFile.Close()
	slog.Info("=== server starting ===", "log", o.logFile)

	now := time.Now()
	p, created, err := LoadOrCreatePKI(o.dir, now)
	if err != nil {
		return err
	}
	// The server certificate is issued afresh on every start; the TVs trust the root, not the leaf.
	notBefore := now.Add(o.leafStart)
	serverCert, err := p.ServerCertVariant(o.chain, o.hosts, notBefore, notBefore.Add(o.leafValidity))
	if err != nil {
		return err
	}

	s := NewServer(p)
	s.heartbeat = o.heartbeat
	s.recordsFile = filepath.Join(o.dir, "records.json")
	s.reportsDir = filepath.Join(o.dir, "reports")
	s.apkFile = o.apk
	if err := s.loadRecords(); err != nil {
		return err
	}

	rootSum := sha256.Sum256(p.Root.Cert.Raw)
	slog.Info("PoC CA ready", "new", created, "root", filepath.Join(o.dir, "root.pem"), "rootSHA256", hex.EncodeToString(rootSum[:]))
	slog.Info("TV listener starting", "addr", o.addr, "hosts", o.hosts, "heartbeat", o.heartbeat,
		"chain", o.chain, "leafNotBefore", serverCert.Leaf.NotBefore, "leafNotAfter", serverCert.Leaf.NotAfter,
		"status", o.status, "apk", o.apk)

	go s.watch(newAddressWatch(o.hosts), o.status)
	srv := &http.Server{
		Addr:              o.addr,
		Handler:           s.Handler(),
		TLSConfig:         s.TLSConfig(serverCert),
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext:       s.connContext,
		ConnState:         s.connState,
		// TLS handshake failures (e.g. a rejected client certificate) and other connection errors.
		ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
		// Without traffic from the TV for a minute, ping it; no answer in 15 s closes the connection.
		// A TV that dropped off the network then shows up in the log within about 75 s, not after
		// TCP gives up.
		HTTP2: &http.HTTP2Config{SendPingTimeout: time.Minute, PingTimeout: 15 * time.Second},
	}
	return srv.ListenAndServeTLS("", "")
}
