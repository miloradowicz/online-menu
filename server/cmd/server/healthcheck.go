package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/miloradowicz/online-tv-menu/server/internal/adminapi"
	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
)

// healthcheckTimeout bounds each of the health check's two checks.
const healthcheckTimeout = 5 * time.Second

// healthcheck checks the server running in the same container (SPEC §14.6), with the same
// configuration: the admin listener's health endpoint answers "ok", and the TV listener completes a
// TLS handshake with the certificate in the secrets folder. It prints the version the server reports,
// which the deploy compares with the one it set. Docker runs it as the container's health check.
func healthcheck(ctx context.Context, cfg config.Config, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+local(cfg.AdminAddr)+healthPath, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("admin listener: %w", err)
	}
	defer resp.Body.Close()
	var h adminapi.Health
	if err := json.UnmarshalRead(resp.Body, &h); err != nil {
		return fmt.Errorf("admin listener: health answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK || h.Status != adminapi.HealthStatusOk {
		return fmt.Errorf("admin listener: health is %d %q, failing: %v", resp.StatusCode, h.Status, h.Failing)
	}

	cert, err := pki.LoadListener(cfg.SecretsDir)
	if err != nil {
		return err
	}
	dialer := &tls.Dialer{Config: &tls.Config{
		// The check is that the listener serves the certificate in the secrets folder; trusting a CA
		// and a hostname would add nothing here.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || !bytes.Equal(cs.PeerCertificates[0].Raw, cert.Certificate[0]) {
				return errors.New("it doesn't serve the certificate in the secrets folder")
			}
			return nil
		},
	}}
	conn, err := dialer.DialContext(ctx, "tcp", local(cfg.TVAddr))
	if err != nil {
		return fmt.Errorf("TV listener: %w", err)
	}
	conn.Close()

	_, err = fmt.Fprintln(stdout, h.Version)
	return err
}

// local turns a listener address into one to connect to: a listener on every interface (":8080")
// is reached on 127.0.0.1.
func local(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}
