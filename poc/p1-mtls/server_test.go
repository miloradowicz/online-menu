package main

// Go test clients for P1.1's done criteria (IMPLEMENTATION_PLAN.md §5).

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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
	ts.EnableHTTP2 = true // the TV's OkHttp uses HTTP/2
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
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: conf, ForceAttemptHTTP2: true}}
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

func TestServerCertVariants(t *testing.T) {
	now := time.Now()
	p, err := NewPKI(now)
	if err != nil {
		t.Fatal(err)
	}
	for variant, want := range map[string]struct {
		certs  int
		issuer *x509.Certificate
	}{
		"normal":          {2, p.ServerInt.Cert},
		"tv-intermediate": {2, p.TVInts[1].Cert},
		"four":            {3, nil}, // leaf + extra intermediate + server intermediate (+ root on the TV = 4)
	} {
		c, err := p.ServerCertVariant(variant, []string{"localhost"}, now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("%s: %v", variant, err)
		}
		if len(c.Certificate) != want.certs {
			t.Fatalf("%s: %d certificates sent, want %d", variant, len(c.Certificate), want.certs)
		}
		if want.issuer != nil && !bytes.Equal(c.Leaf.RawIssuer, want.issuer.RawSubject) {
			t.Fatalf("%s: wrong issuer %s", variant, c.Leaf.Issuer)
		}
	}
}

func TestReportIsSaved(t *testing.T) {
	e := newEnv(t)
	e.s.reportsDir = t.TempDir()
	resp, err := e.client(nil).Post(e.ts.URL+"/poc/report", "text/plain", strings.NewReader("android=11\n"))
	if err != nil {
		t.Fatal(err)
	}
	name, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("report: status %d", resp.StatusCode)
	}
	files, _ := filepath.Glob(filepath.Join(e.s.reportsDir, "report-*.txt"))
	if len(files) != 1 || filepath.Base(files[0]) != string(name) {
		t.Fatalf("expected one saved report named in the answer (%q), found %v", name, files)
	}
}

// TestControlCommand: a command sent to /poc/command reaches the app's control stream, and the result
// the app posts comes back as the command's answer.
func TestControlCommand(t *testing.T) {
	e := newEnv(t)
	stream := e.client(nil)
	stream.Timeout = 0
	resp, err := stream.Get(e.ts.URL + "/poc/control?id=abcdef0123456789&model=test&version=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewReader(resp.Body)
	readEvent := func() (name, data string) {
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			case line == "":
				return name, data
			}
		}
	}
	if name, _ := readEvent(); name != "heartbeat" {
		t.Fatalf("first event %q, want heartbeat", name)
	}

	answer := make(chan string, 1)
	go func() {
		r, err := e.client(nil).Post(e.ts.URL+"/poc/command?tv=abcd&do=state&wait=4s", "text/plain", nil)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		answer <- string(b)
	}()
	name, data := readEvent()
	var cmd struct {
		ID string `json:"id"`
		Do string `json:"do"`
	}
	if err := json.Unmarshal([]byte(data), &cmd); name != "command" || err != nil || cmd.Do != "state" {
		t.Fatalf("got event %q %s (%v), want the command", name, data, err)
	}
	r, err := e.client(nil).Post(e.ts.URL+"/poc/result?cmd="+cmd.ID+"&tv=abcdef0123456789", "text/plain", strings.NewReader("State: HTTP 200"))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if got := <-answer; !strings.Contains(got, "abcdef0123456789 (test, version 1") || !strings.Contains(got, "State: HTTP 200") {
		t.Fatalf("command answered %q", got)
	}
}

func TestApkServedWithHash(t *testing.T) {
	e := newEnv(t)
	e.s.apkFile = filepath.Join(t.TempDir(), "app.apk")
	resp, err := e.client(nil).Get(e.ts.URL + "/poc/apk")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("no APK: status %d, want 404", resp.StatusCode)
	}
	apk := []byte("not really an APK")
	if err := os.WriteFile(e.s.apkFile, apk, 0o600); err != nil {
		t.Fatal(err)
	}
	resp, err = e.client(nil).Get(e.ts.URL + "/poc/apk")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	sum := sha256.Sum256(apk)
	if string(body) != string(apk) || resp.Header.Get("X-Apk-Sha256") != hex.EncodeToString(sum[:]) {
		t.Fatalf("got %q with hash %s", body, resp.Header.Get("X-Apk-Sha256"))
	}
}

func TestApkVersion(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	e.s.apkFile = filepath.Join(dir, "app.apk")
	get := func() (int, map[string]any) {
		resp, err := e.client(nil).Get(e.ts.URL + "/poc/apk/version")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&v)
		return resp.StatusCode, v
	}
	if status, _ := get(); status != http.StatusNotFound {
		t.Fatalf("no APK: status %d, want 404", status)
	}
	apk := []byte("apk")
	_ = os.WriteFile(e.s.apkFile, apk, 0o600)
	if status, _ := get(); status != http.StatusNotFound {
		t.Fatalf("no metadata: status %d, want 404", status)
	}
	meta := `{"elements":[{"versionCode":486155,"outputFile":"app.apk"}]}`
	_ = os.WriteFile(filepath.Join(dir, "output-metadata.json"), []byte(meta), 0o600)
	status, v := get()
	sum := sha256.Sum256(apk)
	if status != http.StatusOK || v["versionCode"] != float64(486155) || v["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("got %d %v", status, v)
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
	if resp.ProtoMajor != 2 {
		t.Fatalf("events over %s, want HTTP/2 like the TV", resp.Proto)
	}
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

// Over HTTP/2 an expired write deadline resets the stream even while it is idle; the stream must
// outlive the per-write limit (regression: found on the TV in P1.2, the stream dropped after 10 s).
func TestStreamOutlivesWriteLimit(t *testing.T) {
	e := newEnv(t)
	e.s.writeLimit = 100 * time.Millisecond
	e.s.heartbeat = 300 * time.Millisecond
	cert, _ := e.register(t)
	events := openStream(t, e, cert)
	for i := 0; i < 3; i++ { // about 600 ms: six write limits
		if ev, ok := nextEvent(t, events); !ok || ev.name != "heartbeat" {
			t.Fatalf("event %d: %+v (open %v)", i, ev, ok)
		}
	}
}

func TestDefaultHeartbeatIs30Seconds(t *testing.T) {
	if got := NewServer(nil).heartbeat; got != 30*time.Second {
		t.Fatalf("default heartbeat %v", got)
	}
}

// syncBuffer is a log destination the test can read while the server writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog sends the default logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *syncBuffer {
	b := &syncBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(newLogHandler(b)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return b
}

// waitForLog waits until the log contains every one of the parts on a single line.
func waitForLog(t *testing.T, b *syncBuffer, parts ...string) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, line := range strings.Split(b.String(), "\n") {
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(line, p)
			}
			if ok {
				return
			}
		}
	}
	t.Fatalf("no log line with %q in:\n%s", parts, b.String())
}

// A night's log must tell why each stream ended and how long the TV was away before it came back.
func TestLogs(t *testing.T) {
	logs := captureLog(t)
	e := newEnv(t)
	cert, rr := e.register(t)
	waitForLog(t, logs, `msg=registered`, "tv="+rr.Code)

	// The TV closes its stream, then opens a new one.
	c := e.client(&cert)
	c.Timeout = 0
	resp, err := c.Get(e.ts.URL + "/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	if ev, _ := nextEvent(t, readEvents(t, resp.Body)); ev.name != "heartbeat" {
		t.Fatalf("first event %q", ev.name)
	}
	waitForLog(t, logs, `msg="stream open"`, "tv="+rr.Code, "openForTV=1")
	resp.Body.Close()
	waitForLog(t, logs, `msg="stream closed"`, "tv="+rr.Code, "heartbeats=1", `reason="ended by the TV or the network"`)

	events := openStream(t, e, cert)
	nextEvent(t, events)
	waitForLog(t, logs, `msg="stream open"`, "away=", `previousClose="ended by the TV or the network"`)

	// Revocation: its own reason; the refused request afterwards is logged with the answer.
	e.s.setRecord(rr.Fingerprint, record{Status: statusRevoked, Code: rr.Code})
	waitForLog(t, logs, `msg="stream closed"`, `reason="certificate revoked (revoked event sent)"`)
	resp, err = e.client(&cert).Get(e.ts.URL + "/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	waitForLog(t, logs, `msg=request`, "path=/v1/events", "status=403", `revoked`, "tv="+rr.Code)

	// The status line and the "not back" warning.
	e.s.logStatus()
	waitForLog(t, logs, `msg=status`, "tv="+rr.Code, `state="NO STREAM"`)
	e.s.mu.Lock()
	e.s.tvs[rr.Code].closedAt = time.Now().Add(-offlineAfter)
	e.s.mu.Unlock()
	e.s.warnAbsent()
	waitForLog(t, logs, `msg="TV not back"`, "tv="+rr.Code)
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
