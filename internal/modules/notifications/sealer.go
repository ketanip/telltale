package notifications

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
)

// Sealer is the encryption port for channel secrets (rule 10). Seal returns nonce || ciphertext || tag bound
// to aad; Open reverses it and fails when aad differs (a sealed value copied to another channel row does not
// open).
type Sealer interface {
	Seal(plain, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// MasterKeyLen is the length of the master key NewAESSealer takes (identity's auth.secret_key_file).
const MasterKeyLen = 32

// sealPurpose is the HMAC label of the subkey: a key used only for channel secrets, so it can never decrypt
// TOTP secrets and the other way round.
const sealPurpose = "telltale/notifications/channel-secret/v1"

// AESSealer is AES-256-GCM with a key derived from the install's master key.
type AESSealer struct{ aead cipher.AEAD }

// NewAESSealer derives the channel-secret key from the 32-byte master key (identity.LoadOrCreateSecretKey):
// HMAC-SHA-256(master, "telltale/notifications/channel-secret/v1").
func NewAESSealer(master []byte) (*AESSealer, error) {
	if len(master) != MasterKeyLen {
		return nil, fmt.Errorf("notifications: master key must be %d bytes, got %d", MasterKeyLen, len(master))
	}
	m := hmac.New(sha256.New, master)
	m.Write([]byte(sealPurpose))
	block, err := aes.NewCipher(m.Sum(nil))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &AESSealer{aead: gcm}, nil
}

// Seal implements Sealer.
func (s *AESSealer) Seal(plain, aad []byte) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.aead.Seal(nonce, nonce, plain, aad), nil
}

// Open implements Sealer.
func (s *AESSealer) Open(sealed, aad []byte) ([]byte, error) {
	ns := s.aead.NonceSize()
	if len(sealed) < ns+s.aead.Overhead() {
		return nil, errors.New("notifications: sealed value too short")
	}
	out, err := s.aead.Open(nil, sealed[:ns], sealed[ns:], aad)
	if err != nil {
		return nil, errors.New("notifications: cannot decrypt channel secrets (wrong auth.secret_key_file?)")
	}
	return out, nil
}
