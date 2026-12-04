package main

// Go test clients for P1.1's done criteria (IMPLEMENTATION_PLAN.md §5).

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

type env struct {
	s   *Server
	ts  *httptest.Server
	pki *PKI
}

func newEnv(t *testing.T) *env {
	t.Helper()
	now := time.Now()
	p, err := NewPKI(now)
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := p.ServerCert([]string{"localhost", "127.0.0.1"}, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(p)
	ts := httptest.NewUnstartedServer(s.Handler())
	ts.TLS = s.TLSConfig(serverCert)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return &env{s: s, ts: ts, pki: p}
}

// client trusts only the PoC root. A client certificate, if given, is always sent, even when the
// server's list of acceptable issuers doesn't name its issuer (a TV might do that too).
func (e *env) client(cert *tls.Certificate) *http.Client {
	roots := x509.NewCertPool()
	roots.AddCert(e.pki.Root.Cert)
	conf := &tls.Config{RootCAs: roots, ServerName: "localhost"}
	if cert != nil {
		conf.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert, nil }
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: conf}}
}

func newCSR(t *testing.T, curve elliptic.Curve) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, csr
}

func postRegister(t *testing.T, e *env, csr []byte) *http.Response {
	t.Helper()
	body, _ := json.Marshal(registerRequest{CSR: base64.StdEncoding.EncodeToString(csr)})
	resp, err := e.client(nil).Post(e.ts.URL+"/v1/register", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// register goes through the registration endpoint and returns a usable client certificate.
func (e *env) register(t *testing.T) (tls.Certificate, registerResponse) {
	t.Helper()
	key, csr := newCSR(t, elliptic.P256())
	resp := postRegister(t, e, csr)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register: status %d", resp.StatusCode)
	}
	var rr registerResponse
	if err := json.NewDecoder(resp.Body).Decode(&rr); err != nil {
		t.Fatal(err)
	}
	der, err := base64.StdEncoding.DecodeString(rr.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, rr
}

// certFrom signs a certificate for a new key directly with ca, from tmpl (no registration).
func certFrom(t *testing.T, ca CA, tmpl *x509.Certificate) tls.Certificate {
	t.Helper()
	key, err := newKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := issue(tmpl, ca.Cert, ca.Key, &key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}
}

func clientTemplate(notBefore, notAfter time.Time, eku x509.ExtKeyUsage) *x509.Certificate {
	return &x509.Certificate{
		Subject:     pkix.Name{CommonName: "test TV"},
		NotBefore:   notBefore,
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{eku},
	}
}

func errorCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	var body struct{ Code string }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Code
}

// expectHandshakeFailure: the request must fail at the TLS level, before any HTTP answer.
func expectHandshakeFailure(t *testing.T, e *env, cert tls.Certificate) {
	t.Helper()
	resp, err := e.client(&cert).Get(e.ts.URL + "/v1/state")
	if err == nil {
		resp.Body.Close()
		t.Fatalf("expected a handshake failure, got HTTP %d", resp.StatusCode)
	}
	t.Logf("handshake failed as expected: %v", err)
}

func TestWithoutCertificate(t *testing.T) {
	e := newEnv(t)
	c := e.client(nil)

	resp, err := c.Get(e.ts.URL + "/v1/time")
	if err != nil {
		t.Fatal(err)
	}
	var tb struct{ ServerTime time.Time }
	if err := json.NewDecoder(resp.Body).Decode(&tb); err != nil || tb.ServerTime.IsZero() {
		t.Fatalf("time endpoint: %v %+v", err, tb)
	}
	resp.Body.Close()
	if _, err := time.Parse(time.RFC3339Nano, resp.Header.Get("X-Server-Time")); err != nil {
		t.Fatalf("X-Server-Time header: %v", err)
	}

	_, csr := newCSR(t, elliptic.P256())
	if resp := postRegister(t, e, csr); resp.StatusCode != http.StatusOK {
		t.Fatalf("register without certificate: status %d", resp.StatusCode)
	}

	resp, err = c.Get(e.ts.URL + "/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, resp) != "certificate_required" {
		t.Fatalf("state without certificate: status %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Server-Time") == "" {
		t.Fatal("error answers must carry the server time too")
	}
}

func TestBothTVIntermediatesAccepted(t *testing.T) {
	e := newEnv(t)
	for _, idx := range []int{0, 1} {
		e.s.signWith = idx
		cert, _ := e.register(t)
		resp, err := e.client(&cert).Get(e.ts.URL + "/v1/state")
		if err != nil {
			t.Fatalf("intermediate %d: %v", idx, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("intermediate %d: status %d", idx, resp.StatusCode)
		}
	}
}

func TestExpiredCertificateRejectedInHandshake(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	cert := certFrom(t, e.pki.TVInts[1], clientTemplate(now.Add(-48*time.Hour), now.Add(-24*time.Hour), x509.ExtKeyUsageClientAuth))
	// On record as active, so only the handshake can be what rejects it.
	e.s.setRecord(Fingerprint(cert.Leaf), record{Status: statusActive})
	expectHandshakeFailure(t, e, cert)
}

func TestUntrustedIssuerRejectedInHandshake(t *testing.T) {
	e := newEnv(t)
	other, err := NewPKI(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := certFrom(t, other.TVInts[1], clientTemplate(now.Add(-time.Hour), now.Add(time.Hour), x509.ExtKeyUsageClientAuth))
	e.s.setRecord(Fingerprint(cert.Leaf), record{Status: statusActive})
	expectHandshakeFailure(t, e, cert)
}

func TestServerIntermediateCannotIssueTVCertificates(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	cert := certFrom(t, e.pki.ServerInt, clientTemplate(now.Add(-time.Hour), now.Add(time.Hour), x509.ExtKeyUsageClientAuth))
	e.s.setRecord(Fingerprint(cert.Leaf), record{Status: statusActive})
	expectHandshakeFailure(t, e, cert)
}

func TestCertificateWithoutClientAuthRejectedInHandshake(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	cert := certFrom(t, e.pki.TVInts[1], clientTemplate(now.Add(-time.Hour), now.Add(time.Hour), x509.ExtKeyUsageServerAuth))
	e.s.setRecord(Fingerprint(cert.Leaf), record{Status: statusActive})
	expectHandshakeFailure(t, e, cert)
}

func TestUnknownAndRevokedAnswers(t *testing.T) {
	e := newEnv(t)
	cert, rr := e.register(t)
	c := e.client(&cert)

	e.s.setRecord(rr.Fingerprint, record{Status: statusRevoked, Code: rr.Code})
	resp, err := c.Get(e.ts.URL + "/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "revoked" {
		t.Fatalf("revoked: status %d", resp.StatusCode)
	}

	e.s.setRecord(rr.Fingerprint, record{}) // forget it, as after restoring an old database
	resp, err = c.Get(e.ts.URL + "/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "unknown" {
		t.Fatalf("unknown: status %d", resp.StatusCode)
	}
}

func TestServerSendsFullChain(t *testing.T) {
	e := newEnv(t)
	resp, err := e.client(nil).Get(e.ts.URL + "/v1/time")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	peer := resp.TLS.PeerCertificates
	if len(peer) != 2 || !peer[1].Equal(e.pki.ServerInt.Cert) {
		t.Fatalf("server should send leaf + server intermediate, sent %d certificates", len(peer))
	}
	chain := resp.TLS.VerifiedChains[0]
	if len(chain) != 3 || !chain[2].Equal(e.pki.Root.Cert) {
		t.Fatalf("chain should be leaf → server intermediate → root, got %d certificates", len(chain))
	}
}

func TestRejectsNonP256Request(t *testing.T) {
	e := newEnv(t)
	_, csr := newCSR(t, elliptic.P384())
	resp := postRegister(t, e, csr)
	if resp.StatusCode != http.StatusBadRequest || errorCode(t, resp) != "invalid_certificate_request" {
		t.Fatalf("P-384 request: status %d", resp.StatusCode)
	}
}

func TestKeyCodeFormat(t *testing.T) {
	_, rr := newEnv(t).register(t)
	if !regexp.MustCompile(`^[A-Z2-7]{4}-[A-Z2-7]{4}$`).MatchString(rr.Code) {
		t.Fatalf("code %q is not ABCD-EFGH Base32", rr.Code)
	}
}

type sseEvent struct {
	name       string
	serverTime time.Time
}

// readEvents reads SSE events from body and sends them on a channel, closed at the end of the stream.
func readEvents(t *testing.T, body io.Reader) <-chan sseEvent {
	t.Helper()
	ch := make(chan sseEvent)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				var d struct{ ServerTime time.Time }
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &d); err == nil {
					ev.serverTime = d.ServerTime
				}
			case line == "":
				ch <- ev
				ev = sseEvent{}
			}
		}
	}()
	return ch
}

func openStream(t *testing.T, e *env, cert tls.Certificate) <-chan sseEvent {
	t.Helper()
	c := e.client(&cert)
	c.Timeout = 0 // a stream stays open
	resp, err := c.Get(e.ts.URL + "/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events: status %d, type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return readEvents(t, resp.Body)
}

func nextEvent(t *testing.T, events <-chan sseEvent) (sseEvent, bool) {
	t.Helper()
	select {
	case ev, ok := <-events:
		return ev, ok
	case <-time.After(2 * time.Second):
		t.Fatal("no event within 2 s")
		return sseEvent{}, false
	}
}

func TestHeartbeats(t *testing.T) {
	e := newEnv(t)
	e.s.heartbeat = 50 * time.Millisecond
	cert, _ := e.register(t)
	events := openStream(t, e, cert)

	start := time.Now()
	var last time.Time
	for i := 0; i < 4; i++ { // the first one arrives at once, then one per interval
		ev, ok := nextEvent(t, events)
		if !ok || ev.name != "heartbeat" || ev.serverTime.IsZero() {
			t.Fatalf("event %d: %+v (open %v)", i, ev, ok)
		}
		if ev.serverTime.Before(last) {
			t.Fatal("server time went backwards")
		}
		last = ev.serverTime
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("4 heartbeats took %v, expected about 3 intervals", elapsed)
	}
}

func TestDefaultHeartbeatIs30Seconds(t *testing.T) {
	if got := NewServer(nil).heartbeat; got != 30*time.Second {
		t.Fatalf("default heartbeat %v", got)
	}
}

func TestRevocationClosesStream(t *testing.T) {
	e := newEnv(t)
	cert, rr := e.register(t)
	events := openStream(t, e, cert)
	if ev, _ := nextEvent(t, events); ev.name != "heartbeat" {
		t.Fatalf("first event %q", ev.name)
	}

	e.s.setRecord(rr.Fingerprint, record{Status: statusRevoked, Code: rr.Code})
	if ev, ok := nextEvent(t, events); !ok || ev.name != "revoked" {
		t.Fatalf("expected a revoked event, got %+v (open %v)", ev, ok)
	}
	if _, ok := nextEvent(t, events); ok {
		t.Fatal("stream should close after the revoked event")
	}
}
