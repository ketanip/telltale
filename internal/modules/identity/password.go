package identity

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2Params are the Argon2id cost parameters. They are written into every hash (PHC string), so raising
// them later only affects new hashes; old ones keep verifying with their own parameters.
type Argon2Params struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
	SaltLen     uint32
	KeyLen      uint32
}

// DefaultArgon2 is RFC 9106's second recommended option (section 4): 64 MiB, 3 passes, 4 lanes, 16-byte
// salt, 32-byte tag. About 50-100 ms on a small VPS core.
var DefaultArgon2 = Argon2Params{MemoryKiB: 64 * 1024, Iterations: 3, Parallelism: 4, SaltLen: 16, KeyLen: 32}

// hashSlots bounds concurrent Argon2 computations: each one holds MemoryKiB of RAM, so a burst of sign-ins
// cannot exhaust memory (2 x 64 MiB at most with the defaults).
var hashSlots = make(chan struct{}, 2)

// maxPasswordBytes bounds the input to the hash.
const maxPasswordBytes = 1024

// HashPassword returns the Argon2id PHC string of password with params p.
func HashPassword(password string, p Argon2Params) (string, error) {
	salt := make([]byte, p.SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hashSlots <- struct{}{}
	key := argon2.IDKey([]byte(password), salt, p.Iterations, p.MemoryKiB, p.Parallelism, p.KeyLen)
	<-hashSlots
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.MemoryKiB, p.Iterations,
		p.Parallelism, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

var errBadHash = errors.New("identity: malformed password hash")

// VerifyPassword reports whether password matches the PHC string encoded, in constant time.
func VerifyPassword(encoded, password string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errBadHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errBadHash
	}
	var p Argon2Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.MemoryKiB, &p.Iterations, &p.Parallelism); err != nil {
		return false, errBadHash
	}
	// Refuse absurd parameters from a tampered row before allocating memory for them.
	if p.MemoryKiB < 8 || p.MemoryKiB > 1<<20 || p.Iterations < 1 || p.Iterations > 64 || p.Parallelism < 1 {
		return false, errBadHash
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false, errBadHash
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false, errBadHash
	}
	if len(password) > maxPasswordBytes {
		password = password[:maxPasswordBytes]
	}
	hashSlots <- struct{}{}
	got := argon2.IDKey([]byte(password), salt, p.Iterations, p.MemoryKiB, p.Parallelism, uint32(len(want)))
	<-hashSlots
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// checkPasswordPolicy enforces the minimum length (in characters) and the byte limit, and refuses a password
// equal to the username.
func checkPasswordPolicy(password, username string, minLen int) error {
	n := utf8.RuneCountInString(password)
	switch {
	case !utf8.ValidString(password):
		return fmt.Errorf("%w: password is not valid text", ErrWeakPassword)
	case n < minLen:
		return fmt.Errorf("%w: password must be at least %d characters", ErrWeakPassword, minLen)
	case len(password) > maxPasswordBytes:
		return fmt.Errorf("%w: password must be at most %d bytes", ErrWeakPassword, maxPasswordBytes)
	case strings.EqualFold(password, username):
		return fmt.Errorf("%w: password must not be the username", ErrWeakPassword)
	case strings.TrimSpace(password) == "":
		return fmt.Errorf("%w: password must not be blank", ErrWeakPassword)
	}
	return nil
}

// tempAlphabet has no look-alike characters (0/O, 1/l/I), so a printed temporary password is easy to type.
const tempAlphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// TempPasswordLength is the length of generated one-time passwords (about 116 bits).
const TempPasswordLength = 20

// randomString returns n characters drawn uniformly from alphabet.
func randomString(n int, alphabet string) string {
	// Rejection sampling over bytes keeps the distribution uniform.
	limit := 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			panic(err) // crypto/rand never fails on supported platforms
		}
		for _, b := range buf {
			if int(b) < limit {
				out = append(out, alphabet[int(b)%len(alphabet)])
				if len(out) == n {
					break
				}
			}
		}
	}
	return string(out)
}

// NewTempPassword returns a random one-time password.
func NewTempPassword() string { return randomString(TempPasswordLength, tempAlphabet) }
