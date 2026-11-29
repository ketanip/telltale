package identity

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// RFC 6238 Appendix B, SHA-1 rows (8 digits, secret "12345678901234567890").
func TestTOTPRFC6238Vectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	cases := []struct {
		unix int64
		want string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	}
	for _, c := range cases {
		step := totpStep(time.Unix(c.unix, 0))
		if got := hotp(secret, step, 8); got != c.want {
			t.Errorf("T=%d: got %s, want %s", c.unix, got, c.want)
		}
		// The 6-digit code is the same truncation mod 10^6.
		if got := TOTPCode(secret, time.Unix(c.unix, 0)); got != c.want[2:] {
			t.Errorf("T=%d 6 digits: got %s, want %s", c.unix, got, c.want[2:])
		}
	}
}

func TestVerifyTOTPSkewAndReplay(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1_800_000_000, 0)
	cur := totpStep(now)
	for _, d := range []int64{-1, 0, 1} {
		code := hotp(secret, cur+d, 6)
		step, ok := verifyTOTP(secret, code, now, 0)
		if !ok || step != cur+d {
			t.Fatalf("drift %d: ok=%v step=%d", d, ok, step)
		}
	}
	if _, ok := verifyTOTP(secret, hotp(secret, cur-2, 6), now, 0); ok {
		t.Fatal("two steps old accepted")
	}
	if _, ok := verifyTOTP(secret, hotp(secret, cur+2, 6), now, 0); ok {
		t.Fatal("two steps ahead accepted")
	}
	// Replay: the step already used (and any earlier) is refused.
	code := hotp(secret, cur, 6)
	if _, ok := verifyTOTP(secret, code, now, cur); ok {
		t.Fatal("replayed code accepted")
	}
	if _, ok := verifyTOTP(secret, hotp(secret, cur-1, 6), now, cur); ok {
		t.Fatal("older code accepted after a newer one was used")
	}
	if _, ok := verifyTOTP(secret, "12345", now, 0); ok {
		t.Fatal("short code accepted")
	}
}

func TestOTPAuthURL(t *testing.T) {
	u := otpauthURL("Acme Errors", "jdoe", []byte("12345678901234567890"))
	for _, w := range []string{"otpauth://totp/Acme%20Errors:jdoe?", "secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "issuer=Acme+Errors", "digits=6", "period=30", "algorithm=SHA1"} {
		if !strings.Contains(u, w) {
			t.Errorf("%s missing %s", u, w)
		}
	}
}

func TestArgon2HashVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery staple", DefaultArgon2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("hash = %s", h)
	}
	if ok, err := VerifyPassword(h, "correct horse battery staple"); !ok || err != nil {
		t.Fatalf("verify = %v, %v", ok, err)
	}
	if ok, _ := VerifyPassword(h, "correct horse battery stapl"); ok {
		t.Fatal("wrong password verified")
	}
	h2, _ := HashPassword("correct horse battery staple", DefaultArgon2)
	if h == h2 {
		t.Fatal("salt not random")
	}
	for _, bad := range []string{"", "$argon2i$v=19$m=65536,t=3,p=4$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=999999999,t=3,p=4$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA", "$argon2id$v=19$m=65536,t=3,p=4$!!$!!"} {
		if _, err := VerifyPassword(bad, "x"); err == nil {
			t.Errorf("malformed hash %q accepted", bad)
		}
	}
}

func TestPasswordPolicy(t *testing.T) {
	if err := checkPasswordPolicy("short", "jdoe", 10); err == nil {
		t.Fatal("short accepted")
	}
	if err := checkPasswordPolicy("jdoe-the-user", "jdoe-the-user", 10); err == nil {
		t.Fatal("password = username accepted")
	}
	if err := checkPasswordPolicy("ünïcödé-pässwörd", "jdoe", 16); err != nil {
		t.Fatalf("16 characters (more bytes) refused: %v", err)
	}
	if p := NewTempPassword(); len(p) != TempPasswordLength || strings.ContainsAny(p, "0O1lI") {
		t.Fatalf("temp password %q", p)
	}
}

func TestSecretKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "secret.key")
	k1, created, err := LoadOrCreateSecretKey(path)
	if err != nil || !created || len(k1) != SecretKeyLen {
		t.Fatalf("create: %v %v %d", err, created, len(k1))
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", st.Mode().Perm(), err)
	}
	k2, created, err := LoadOrCreateSecretKey(path)
	if err != nil || created || !bytes.Equal(k1, k2) {
		t.Fatalf("reload: %v %v", err, created)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreateSecretKey(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("world-readable key accepted: %v", err)
	}
}

func TestSealBoundToUser(t *testing.T) {
	k, err := NewKeys(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := k.seal([]byte("secret"), userAAD(1))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := k.open(sealed, userAAD(1)); err != nil || string(got) != "secret" {
		t.Fatalf("open = %q, %v", got, err)
	}
	if _, err := k.open(sealed, userAAD(2)); err == nil {
		t.Fatal("ciphertext opened for another user")
	}
	other, _ := NewKeys(bytes.Repeat([]byte{8}, 32))
	if _, err := other.open(sealed, userAAD(1)); err == nil {
		t.Fatal("ciphertext opened with another key")
	}
}

func TestSanitizeSVG(t *testing.T) {
	in := `<?xml version="1.0"?>
<!DOCTYPE svg>
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" xmlns:inkscape="http://www.inkscape.org/namespaces/inkscape" viewBox="0 0 10 10" onload="alert(1)">
  <!-- a comment -->
  <script>alert(1)</script>
  <style>@import url(https://evil.example/x.css);</style>
  <foreignObject><div xmlns="http://www.w3.org/1999/xhtml">hi</div></foreignObject>
  <inkscape:thing/>
  <defs><linearGradient id="g"><stop offset="0" stop-color="#fff"/></linearGradient></defs>
  <rect width="10" height="10" fill="url(#g)" ONCLICK="x()" inkscape:label="bg"/>
  <rect fill="url(https://evil.example/p)" style="fill: url( 'https://evil.example/a' )"/>
  <a href="javascript:alert(1)"><text>t</text></a>
  <use xlink:href="#g"/><use href="https://evil.example/s.svg#x"/>
  <path d="M0 0" style="fill:red" filter="url(&quot;#f&quot;)"/>
  <image href="data:image/png;base64,AAAA"/>
  <animate attributeName="href" to="javascript:alert(1)"/>
  <text fill="&#x6A;avascript:alert(1)">5 &lt; 6</text>
</svg>`
	out, err := SanitizeSVG([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, bad := range []string{"script", "onload", "ONCLICK", "onclick", "@import", "foreignObject", "inkscape", "evil.example",
		"javascript", "<!--", "DOCTYPE", "<?xml", "data:", "animate", "<image", "<a "} {
		if strings.Contains(s, bad) {
			t.Errorf("output still contains %q:\n%s", bad, s)
		}
	}
	for _, good := range []string{`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10">`,
		`fill="url(#g)"`, `<use xlink:href="#g">`, `style="fill:red"`, `filter="url(&#34;#f&#34;)"`, `5 &lt; 6`, `<stop offset="0" stop-color="#fff"></stop>`} {
		if !strings.Contains(s, good) {
			t.Errorf("output lost %q:\n%s", good, s)
		}
	}
	// The output is itself valid and sanitising it again changes nothing.
	again, err := SanitizeSVG(out)
	if err != nil || !bytes.Equal(again, out) {
		t.Fatalf("not idempotent: %v\n%s\n%s", err, out, again)
	}
	for name, bad := range map[string]string{
		"not svg root": `<html><svg/></html>`,
		"broken":       `<svg><g></svg>`,
		"entity":       `<!DOCTYPE svg [<!ENTITY x "boom">]><svg>&x;</svg>`,
		"empty":        ``,
		"png garbage":  "\x89PNG",
	} {
		if _, err := SanitizeSVG([]byte(bad)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	out, err = SanitizeSVG([]byte(`<svg viewBox="0 0 1 1"><circle r="1"/></svg>`))
	if err != nil || !strings.HasPrefix(string(out), `<svg viewBox="0 0 1 1" xmlns="http://www.w3.org/2000/svg">`) {
		t.Fatalf("xmlns not added: %s %v", out, err)
	}
}

func TestContrast(t *testing.T) {
	if r := ContrastRatio("#000000", "#ffffff"); r < 20.99 || r > 21.01 {
		t.Fatalf("black/white = %f", r)
	}
	if r := ContrastRatio("#777777", "#ffffff"); r < 4.47 || r > 4.49 {
		t.Fatalf("#777/white = %f, want 4.48", r)
	}
	c := Contrast("primary_light", "#2563eb", LightBackground)
	if c.Ratio < 5 || c.Foreground != "#ffffff" || !c.TextOK {
		t.Fatalf("blue check = %+v", c)
	}
	if c := Contrast("primary_light", "#fde047", LightBackground); c.Ratio >= MinUIContrast || c.Foreground != "#000000" {
		t.Fatalf("yellow on white = %+v", c)
	}
	if _, _, err := checkColours(Colours{PrimaryLight: "#FDE047", PrimaryDark: "#fde047"}); err == nil ||
		!strings.Contains(err.Error(), "primary_light #fde047") || strings.Contains(err.Error(), "primary_dark") {
		t.Fatalf("err = %v", err)
	}
	c2, checks, err := checkColours(Colours{PrimaryLight: "#25E", AccentDark: "#a78bfa"})
	if err != nil || c2.PrimaryLight != "#2255ee" || len(checks) != 2 {
		t.Fatalf("normalised = %+v %v %v", c2, checks, err)
	}
	if _, _, err := checkColours(Colours{PrimaryLight: "blue"}); err == nil {
		t.Fatal("named colour accepted")
	}
}
