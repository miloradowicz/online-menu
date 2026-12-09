// Package pki loads the private CA's files from the secrets folder (SPEC §3.6, §9.1).
//
// Each .crt file holds its full chain up to the root, in order, and its key is in the .key file of
// the same name. Files are named by their place in the hierarchy.
package pki

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// The TV listener's certificate files in the secrets folder (SPEC §3.6).
const (
	ListenerCertFile = "root.server-ca.tv-listener.crt"
	ListenerKeyFile  = "root.server-ca.tv-listener.key"
)

// LoadListener loads the TV listener's certificate from dir and checks its chain: exactly the
// listener's certificate, the server intermediate and the root, each signed by the next; the
// intermediate a CA for server authentication only that can't create further CAs; the key matching
// the listener's certificate (SPEC §9.1, §9.3). TVs reject anything else, so a wrong file stops the
// start instead.
func LoadListener(dir string) (tls.Certificate, error) {
	certPath := filepath.Join(dir, ListenerCertFile)
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, ListenerKeyFile))
	if err != nil {
		return tls.Certificate{}, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM) // also checks that the key matches the first certificate
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("%s and its key: %w", certPath, err)
	}
	if err := checkListenerChain(pair.Certificate); err != nil {
		return tls.Certificate{}, fmt.Errorf("%s: %w", certPath, err)
	}
	return pair, nil
}

// checkListenerChain checks the listener's chain, given as DER certificates.
func checkListenerChain(chain [][]byte) error {
	if len(chain) != 3 {
		return fmt.Errorf("must hold exactly three certificates (TV listener, server intermediate, root), holds %d", len(chain))
	}
	certs := make([]*x509.Certificate, len(chain))
	for i, der := range chain {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return fmt.Errorf("certificate %d: %w", i+1, err)
		}
		certs[i] = c
	}
	leaf, intermediate, root := certs[0], certs[1], certs[2]

	var errs []error
	if err := root.CheckSignatureFrom(root); err != nil || !root.IsCA {
		errs = append(errs, errors.New("certificate 3 isn't a self-signed root CA"))
	}
	switch {
	case !intermediate.IsCA:
		errs = append(errs, errors.New("certificate 2 isn't a CA"))
	case intermediate.CheckSignatureFrom(root) != nil:
		errs = append(errs, errors.New("certificate 2 isn't signed by the root (certificate 3)"))
	}
	if !intermediate.MaxPathLenZero || intermediate.MaxPathLen != 0 {
		errs = append(errs, errors.New("certificate 2 (server intermediate) must have pathLen=0"))
	}
	if !slices.Equal(intermediate.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) || len(intermediate.UnknownExtKeyUsage) > 0 {
		errs = append(errs, errors.New("certificate 2 (server intermediate) must be for server authentication only"))
	}
	if leaf.IsCA {
		errs = append(errs, errors.New("certificate 1 (TV listener) must not be a CA"))
	}
	if leaf.CheckSignatureFrom(intermediate) != nil {
		errs = append(errs, errors.New("certificate 1 (TV listener) isn't signed by the server intermediate (certificate 2)"))
	}
	if !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth) {
		errs = append(errs, errors.New("certificate 1 (TV listener) isn't for server authentication"))
	}
	return errors.Join(errs...)
}
