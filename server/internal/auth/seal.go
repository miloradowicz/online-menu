package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// Sealer encrypts and decrypts refresh tokens with AES-256-GCM (SPEC §4.3). The session's id is the
// associated data: a token copied into another session's row doesn't decrypt there.
type Sealer struct {
	aead cipher.AEAD
}

// NewSealer returns a Sealer with key, which must be 32 bytes.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("the refresh-token key must be 32 bytes, not %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	// A random nonce for each token, put in front of the ciphertext.
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// Seal encrypts token for the session id.
func (s *Sealer) Seal(token string, session uuid.UUID) []byte {
	return s.aead.Seal(nil, nil, []byte(token), session[:])
}

// ErrUnsealable is a token that doesn't decrypt: another key, another session, or changed data. The
// session ends (SPEC §4.3).
var ErrUnsealable = errors.New("the refresh token doesn't decrypt")

// Open decrypts a token sealed for the session id.
func (s *Sealer) Open(sealed []byte, session uuid.UUID) (string, error) {
	token, err := s.aead.Open(nil, nil, sealed, session[:])
	if err != nil {
		return "", ErrUnsealable
	}
	return string(token), nil
}
