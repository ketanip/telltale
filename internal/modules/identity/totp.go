package identity

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 default; authenticator apps expect SHA-1
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// TOTP parameters (D24): RFC 6238, SHA-1, 6 digits, 30-second steps, one step of drift either way.
const (
	TOTPDigits    = 6
	TOTPPeriod    = 30 * time.Second
	TOTPSkew      = 1
	totpSecretLen = 20 // 160 bits, RFC 4226 recommendation
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// newTOTPSecret returns a random 20-byte secret.
func newTOTPSecret() []byte {
	s := make([]byte, totpSecretLen)
	if _, err := rand.Read(s); err != nil {
		panic(err)
	}
	return s
}

// totpStep is the RFC 6238 time step counter of t.
func totpStep(t time.Time) int64 { return t.Unix() / int64(TOTPPeriod/time.Second) }

// hotp is RFC 4226 HOTP with SHA-1 and digits digits.
func hotp(secret []byte, counter int64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	code := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, code%mod)
}

// TOTPCode returns the code for secret at t (exported for tests and the setup screen preview).
func TOTPCode(secret []byte, t time.Time) string { return hotp(secret, totpStep(t), TOTPDigits) }

// verifyTOTP checks code against the steps around now and returns the matching step. Steps at or below
// lastUsed are never accepted (single use, D24). All candidate steps are compared, in constant time each.
func verifyTOTP(secret []byte, code string, now time.Time, lastUsed int64) (step int64, ok bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != TOTPDigits {
		return 0, false
	}
	cur := totpStep(now)
	for d := -TOTPSkew; d <= TOTPSkew; d++ {
		s := cur + int64(d)
		if s <= lastUsed || s < 0 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(secret, s, TOTPDigits)), []byte(code)) == 1 && !ok {
			step, ok = s, true
		}
	}
	return step, ok
}

// otpauthURL is the Key Uri Format understood by authenticator apps:
// otpauth://totp/Issuer:account?secret=...&issuer=Issuer&algorithm=SHA1&digits=6&period=30
func otpauthURL(issuer, account string, secret []byte) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", b32.EncodeToString(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(TOTPDigits))
	q.Set("period", fmt.Sprint(int(TOTPPeriod/time.Second)))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// Recovery codes: 10 per user, 10 characters from the look-alike-free alphabet (about 57 bits), shown as
// xxxxx-xxxxx. Comparison ignores case, dashes and spaces.
const (
	RecoveryCodeCount = 10
	recoveryAlphabet  = "abcdefghijkmnpqrstuvwxyz23456789"
	recoveryCodeLen   = 10
)

func newRecoveryCode() string {
	s := randomString(recoveryCodeLen, recoveryAlphabet)
	return s[:5] + "-" + s[5:]
}

func normaliseRecoveryCode(c string) string {
	c = strings.ToLower(c)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, c)
}

// looksLikeRecoveryCode distinguishes a recovery code from a 6-digit TOTP code.
func looksLikeRecoveryCode(c string) bool { return len(normaliseRecoveryCode(c)) == recoveryCodeLen }
