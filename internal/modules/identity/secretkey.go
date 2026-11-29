package identity

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// SecretKeyLen is the length of the master key in auth.secret_key_file.
const SecretKeyLen = 32

// Keys holds the keys derived from the master secret key. The master key itself is never used directly:
// each purpose gets its own HMAC-derived subkey, so one use cannot be turned against another.
type Keys struct {
	totp     cipher.AEAD // AES-256-GCM for TOTP secrets
	recovery []byte      // HMAC-SHA-256 key for recovery-code hashes
}

// NewKeys derives the identity keys from a 32-byte master key.
func NewKeys(master []byte) (*Keys, error) {
	if len(master) != SecretKeyLen {
		return nil, fmt.Errorf("identity: secret key must be %d bytes, got %d", SecretKeyLen, len(master))
	}
	block, err := aes.NewCipher(derive(master, "telltale/identity/totp-secret/v1"))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Keys{totp: gcm, recovery: derive(master, "telltale/identity/recovery-code/v1")}, nil
}

func derive(master []byte, purpose string) []byte {
	m := hmac.New(sha256.New, master)
	m.Write([]byte(purpose))
	return m.Sum(nil)
}

// seal encrypts plain as nonce || ciphertext || tag, bound to aad (the user id) so a ciphertext copied to
// another user's row does not decrypt.
func (k *Keys) seal(plain, aad []byte) ([]byte, error) {
	nonce := make([]byte, k.totp.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.totp.Seal(nonce, nonce, plain, aad), nil
}

func (k *Keys) open(sealed, aad []byte) ([]byte, error) {
	ns := k.totp.NonceSize()
	if len(sealed) < ns+k.totp.Overhead() {
		return nil, errors.New("identity: sealed value too short")
	}
	out, err := k.totp.Open(nil, sealed[:ns], sealed[ns:], aad)
	if err != nil {
		return nil, errors.New("identity: cannot decrypt TOTP secret (wrong auth.secret_key_file?)")
	}
	return out, nil
}

func (k *Keys) recoveryHash(userID int64, code string) []byte {
	m := hmac.New(sha256.New, k.recovery)
	_, _ = fmt.Fprintf(m, "%d:%s", userID, normaliseRecoveryCode(code))
	return m.Sum(nil)
}

// LoadOrCreateSecretKey reads the master key from path (64 hex characters, surrounding whitespace allowed).
// When the file does not exist it creates it with a new random key, mode 0600, creating the parent folder
// (0700) if needed; created reports that. A key file readable by group or others is refused.
func LoadOrCreateSecretKey(path string) (key []byte, created bool, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		key = make([]byte, SecretKeyLen)
		if _, err := rand.Read(key); err != nil {
			return nil, false, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, false, fmt.Errorf("create folder for auth.secret_key_file: %w", err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if errors.Is(err, fs.ErrExist) { // created by a concurrent start: read that one
				return LoadOrCreateSecretKey(path)
			}
			return nil, false, fmt.Errorf("create auth.secret_key_file: %w", err)
		}
		_, werr := f.WriteString(hex.EncodeToString(key) + "\n")
		serr := f.Sync()
		cerr := f.Close()
		if err := errors.Join(werr, serr, cerr); err != nil {
			_ = os.Remove(path)
			return nil, false, fmt.Errorf("write auth.secret_key_file: %w", err)
		}
		return key, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read auth.secret_key_file: %w", err)
	}
	if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
		return nil, false, fmt.Errorf("auth.secret_key_file %s is readable by other users (mode %s): chmod 600 it", path, st.Mode().Perm())
	}
	key, err = hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != SecretKeyLen {
		return nil, false, fmt.Errorf("auth.secret_key_file %s must hold %d hex characters", path, SecretKeyLen*2)
	}
	return key, false, nil
}
