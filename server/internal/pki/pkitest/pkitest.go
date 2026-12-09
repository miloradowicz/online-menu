// Package pkitest makes throwaway certificate chains for tests and for the development setup
// (cmd/devsecrets). The real ones come from the offline CA tool (server/cmd/ca).
package pkitest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// T is what this package needs of a test: a testing.TB, or a command's stand-in that stops it.
type T interface {
	Helper()
	Fatal(args ...any)
}

// Cert is a certificate with its key.
type Cert struct {
	DER []byte
	Key *ecdsa.PrivateKey
}

// Chain is a TV listener chain as the CA tool makes it (SPEC §9.1).
type Chain struct {
	Root, Intermediate, Listener Cert
}

// Options change a chain, to make broken ones.
type Options struct {
	IntermediateUsage     []x509.ExtKeyUsage // default: server authentication only
	IntermediateNoPathLen bool               // no pathLen=0
	Validity              time.Duration      // how long the certificates last; default 24 hours
	ListenerNames         []string           // more host names for the listener, besides localhost
}

// NewChain makes a root, a server intermediate and a TV listener certificate for localhost,
// 127.0.0.1 and o.ListenerNames.
func NewChain(t T, o Options) Chain {
	t.Helper()
	usage := o.IntermediateUsage
	if usage == nil {
		usage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	validity := o.Validity
	if validity == 0 {
		validity = 24 * time.Hour
	}
	sign := func(template *x509.Certificate, parent *Cert) Cert {
		t.Helper()
		return issue(t, template, parent, validity)
	}
	root := sign(&x509.Certificate{
		Subject: pkix.Name{CommonName: "Test root"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign,
	}, nil)
	pathLen, pathLenZero := 0, true // pathLen=0
	if o.IntermediateNoPathLen {
		pathLen, pathLenZero = -1, false // no path length limit
	}
	intermediate := sign(&x509.Certificate{
		Subject: pkix.Name{CommonName: "Test server intermediate"}, IsCA: true, BasicConstraintsValid: true,
		MaxPathLen: pathLen, MaxPathLenZero: pathLenZero,
		KeyUsage: x509.KeyUsageCertSign, ExtKeyUsage: usage,
	}, &root)
	listener := sign(&x509.Certificate{
		Subject: pkix.Name{CommonName: "localhost"}, DNSNames: append([]string{"localhost"}, o.ListenerNames...),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, &intermediate)
	return Chain{Root: root, Intermediate: intermediate, Listener: listener}
}

// issue makes a certificate from template, valid from an hour ago for validity, signed by parent, or
// self-signed when parent is nil.
func issue(t T, template *x509.Certificate, parent *Cert, validity time.Duration) Cert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		t.Fatal(err)
	}
	template.SerialNumber = serial
	template.NotBefore = time.Now().Add(-time.Hour)
	template.NotAfter = time.Now().Add(validity)
	signer, parentCert := key, template
	if parent != nil {
		signer = parent.Key
		if parentCert, err = x509.ParseCertificate(parent.DER); err != nil {
			t.Fatal(err)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parentCert, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	return Cert{DER: der, Key: key}
}

// Write writes certs, in the given order, into dir/certFile and key into dir/keyFile, as PEM.
func Write(t T, dir, certFile, keyFile string, key *ecdsa.PrivateKey, certs ...Cert) {
	t.Helper()
	var certPEM []byte
	for _, c := range certs {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.DER})...)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(filepath.Join(dir, certFile), certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, keyFile), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
}
