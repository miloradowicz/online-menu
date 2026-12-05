package main

// A throwaway private CA for P1 (SPEC §9.1):
//   root ─┬─ server intermediate (server-auth only, pathLen=0) ── server certificate
//         └─ TV intermediates, old and new (client-auth only, pathLen=0) ── TV certificates
// All keys are EC P-256.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

const year = 365 * 24 * time.Hour

// CA is a CA certificate with its private key.
type CA struct {
	Cert *x509.Certificate
	Key  *ecdsa.PrivateKey
}

// PKI holds the PoC's CA hierarchy.
type PKI struct {
	Root      CA
	ServerInt CA
	TVInts    [2]CA // [0] old, [1] new: both trusted, as during a replacement
}

func newKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

// issue signs tmpl for pub with parent's key. For a self-signed certificate, parent is tmpl itself.
func issue(tmpl, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, pub any) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	tmpl.SerialNumber = serial
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, parentKey)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// newCA creates a root (parent == nil) or an intermediate with pathLen=0 and the given usages.
func newCA(name string, parent *CA, eku []x509.ExtKeyUsage, now time.Time, validity time.Duration) (CA, error) {
	key, err := newKey()
	if err != nil {
		return CA{}, err
	}
	tmpl := &x509.Certificate{
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(validity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExtKeyUsage:           eku,
	}
	parentCert, parentKey := tmpl, key
	if parent != nil {
		tmpl.MaxPathLen, tmpl.MaxPathLenZero = 0, true
		parentCert, parentKey = parent.Cert, parent.Key
	}
	cert, err := issue(tmpl, parentCert, parentKey, &key.PublicKey)
	if err != nil {
		return CA{}, err
	}
	return CA{Cert: cert, Key: key}, nil
}

// NewPKI creates a fresh hierarchy.
func NewPKI(now time.Time) (*PKI, error) {
	var p PKI
	var err error
	if p.Root, err = newCA("PoC Root CA", nil, nil, now, 20*year); err != nil {
		return nil, err
	}
	if p.ServerInt, err = newCA("PoC Server Intermediate", &p.Root, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, now, 5*year); err != nil {
		return nil, err
	}
	for i, name := range []string{"PoC TV Intermediate (old)", "PoC TV Intermediate (new)"} {
		if p.TVInts[i], err = newCA(name, &p.Root, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, now, 5*year); err != nil {
			return nil, err
		}
	}
	return &p, nil
}

// ServerCert issues the TV listener's certificate and returns it with its chain (leaf + server
// intermediate; the root is built into the TV).
func (p *PKI) ServerCert(hosts []string, notBefore, notAfter time.Time) (tls.Certificate, error) {
	return p.serverCert(hosts, notBefore, notAfter, p.ServerInt, nil)
}

// ServerCertVariant issues a server certificate with a deliberately wrong chain, to test the TV's
// checks in P1.2:
//   - "normal": leaf → server intermediate (correct);
//   - "tv-intermediate": leaf issued by a TV intermediate (wrong role);
//   - "four": leaf → extra intermediate → server intermediate (one certificate too many).
func (p *PKI) ServerCertVariant(variant string, hosts []string, notBefore, notAfter time.Time) (tls.Certificate, error) {
	switch variant {
	case "normal":
		return p.ServerCert(hosts, notBefore, notAfter)
	case "tv-intermediate":
		return p.serverCert(hosts, notBefore, notAfter, p.TVInts[1], nil)
	case "four":
		extra, err := newCA("PoC Extra Intermediate", &p.ServerInt, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, notBefore, notAfter.Sub(notBefore))
		if err != nil {
			return tls.Certificate{}, err
		}
		return p.serverCert(hosts, notBefore, notAfter, extra, p.ServerInt.Cert)
	}
	return tls.Certificate{}, fmt.Errorf("unknown chain variant %q", variant)
}

// serverCert issues a server certificate with issuer and sends issuer (and above, if given) with it.
func (p *PKI) serverCert(hosts []string, notBefore, notAfter time.Time, issuer CA, above *x509.Certificate) (tls.Certificate, error) {
	key, err := newKey()
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: hosts[0]},
		NotBefore:   notBefore,
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip) // PoC only: production uses a hostname
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	leaf, err := issue(tmpl, issuer.Cert, issuer.Key, &key.PublicKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	chain := [][]byte{leaf.Raw, issuer.Cert.Raw}
	if above != nil {
		chain = append(chain, above.Raw)
	}
	return tls.Certificate{Certificate: chain, PrivateKey: key, Leaf: leaf}, nil
}

// SignTV checks a TV's certificate request (PKCS#10, DER) and signs it with TV intermediate tvInt.
func (p *PKI) SignTV(csrDER []byte, tvInt int, notBefore, notAfter time.Time) (*x509.Certificate, error) {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, fmt.Errorf("parse certificate request: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("certificate request signature: %w", err)
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("certificate request must use an EC P-256 key")
	}
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: KeyCode(pub)},
		NotBefore:   notBefore,
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	ca := p.TVInts[tvInt]
	return issue(tmpl, ca.Cert, ca.Key, pub)
}

// KeyCode is the code shown on the TV: the first 8 Base32 characters of the public-key fingerprint,
// as ABCD-EFGH (SPEC §2).
func KeyCode(pub any) string {
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "????-????"
	}
	sum := sha256.Sum256(spki)
	s := base32.StdEncoding.EncodeToString(sum[:])[:8]
	return s[:4] + "-" + s[4:]
}

// Fingerprint identifies a certificate on record: SHA-256 of its DER encoding, in hex.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// --- Saving and loading, so the root built into the TV app survives server restarts. ---

var caFiles = [4]string{"root", "server-intermediate", "tv-intermediate-old", "tv-intermediate-new"}

func (p *PKI) cas() [4]*CA { return [4]*CA{&p.Root, &p.ServerInt, &p.TVInts[0], &p.TVInts[1]} }

// Save writes every CA certificate (name.pem) and key (name.key) to dir.
func (p *PKI) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for i, ca := range p.cas() {
		keyDER, err := x509.MarshalECPrivateKey(ca.Key)
		if err != nil {
			return err
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		if err := os.WriteFile(filepath.Join(dir, caFiles[i]+".pem"), certPEM, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, caFiles[i]+".key"), keyPEM, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// LoadOrCreatePKI loads the hierarchy from dir, or creates and saves a new one.
func LoadOrCreatePKI(dir string, now time.Time) (p *PKI, created bool, err error) {
	if _, err := os.Stat(filepath.Join(dir, "root.pem")); errors.Is(err, os.ErrNotExist) {
		if p, err = NewPKI(now); err != nil {
			return nil, false, err
		}
		return p, true, p.Save(dir)
	}
	p = &PKI{}
	for i, ca := range p.cas() {
		if ca.Cert, err = readCert(filepath.Join(dir, caFiles[i]+".pem")); err != nil {
			return nil, false, err
		}
		if ca.Key, err = readKey(filepath.Join(dir, caFiles[i]+".key")); err != nil {
			return nil, false, err
		}
	}
	return p, false, nil
}

func readPEM(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s: no PEM block", path)
	}
	return block.Bytes, nil
}

func readCert(path string) (*x509.Certificate, error) {
	der, err := readPEM(path)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

func readKey(path string) (*ecdsa.PrivateKey, error) {
	der, err := readPEM(path)
	if err != nil {
		return nil, err
	}
	return x509.ParseECPrivateKey(der)
}
