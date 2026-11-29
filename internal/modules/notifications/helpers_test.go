package notifications

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var t0 = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) // a Monday

func testDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

func testSealer(t *testing.T) *AESSealer {
	t.Helper()
	s, err := NewAESSealer([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type fakeUsers struct{ users map[int64]Recipient }

func (f fakeUsers) Recipient(_ context.Context, id int64) (Recipient, error) { return f.users[id], nil }
func (f fakeUsers) Recipients(context.Context) ([]Recipient, error) {
	var out []Recipient
	for i := int64(1); i <= int64(len(f.users))+5; i++ {
		if r, ok := f.users[i]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

type harness struct {
	svc   *Service
	db    *db.DB
	clock *clock.Fake
	smtp  *fakeSMTP
}

var admin = activity.UserActor(1, "ada", activity.ViaUI)

// newHarness builds a service whose HTTP adapters may reach httptest servers (loopback) and whose e-mail
// goes to a fake SMTP server when smtp is true.
func newHarness(t *testing.T, withSMTP bool) *harness {
	t.Helper()
	h := &harness{db: testDB(t), clock: clock.NewFake(t0)}
	cfg := config.Notifications{SendTimeout: 5 * time.Second, MaxAttempts: 3, TelegramAPIURL: "http://127.0.0.1:1",
		SMTP: config.SMTP{Security: config.SMTPNone, Timeout: 5 * time.Second, From: "Telltale <telltale@example.test>"}}
	if withSMTP {
		h.smtp = startSMTP(t, nil)
		host, port, _ := net.SplitHostPort(h.smtp.addr)
		cfg.SMTP.Host = host
		cfg.SMTP.Port = atoi(port)
	}
	ads, err := OpenAll(Env{Config: cfg, HTTP: NewHTTPClient(true, 5*time.Second), Clock: h.clock})
	if err != nil {
		t.Fatal(err)
	}
	users := fakeUsers{users: map[int64]Recipient{
		1: {ID: 1, Name: "ada", Email: "ada@example.test", Active: true},
		2: {ID: 2, Name: "bo", Email: "bo@example.test", Active: true},
		3: {ID: 3, Name: "cy", Email: "", Active: true},
	}}
	h.svc, err = New(Deps{DB: h.db, Clock: h.clock, Sealer: testSealer(t), Adapters: ads, Users: users,
		Branding: StaticBrand(BuildBrand("Acme Errors", []string{"logo_light"}, "https://errors.example.test", "")),
		BaseURL:  "https://errors.example.test", MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func (h *harness) int(t *testing.T, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := h.db.Read().QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (h *harness) exec(ctx context.Context, q string, args ...any) error {
	return h.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	})
}

// ---- fake SMTP server ----

type mailMsg struct {
	from string
	to   []string
	data string
}

type fakeSMTP struct {
	addr   string
	tls    *tls.Config // non-nil: offers STARTTLS
	mu     sync.Mutex
	mails  []mailMsg
	reject string // reply to RCPT when set, e.g. "550 no such user"
}

func startSMTP(t *testing.T, tc *tls.Config) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{addr: ln.Addr().String(), tls: tc}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMTP) messages() []mailMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mailMsg(nil), f.mails...)
}

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	r, w := bufio.NewReader(c), bufio.NewWriter(c)
	say := func(s string) { _, _ = w.WriteString(s + "\r\n"); _ = w.Flush() }
	say("220 fake.example.test ESMTP")
	var cur mailMsg
	secured := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			if f.tls != nil && !secured {
				say("250-fake.example.test")
				say("250 STARTTLS")
			} else {
				say("250 fake.example.test")
			}
		case cmd == "STARTTLS" && f.tls != nil:
			say("220 go ahead")
			tc := tls.Server(c, f.tls)
			if err := tc.Handshake(); err != nil {
				return
			}
			c = tc
			r, w = bufio.NewReader(tc), bufio.NewWriter(tc)
			secured = true
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			cur = mailMsg{from: strings.Trim(strings.TrimSpace(line)[10:], "<>")}
			say("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			if f.reject != "" {
				say(f.reject)
				continue
			}
			cur.to = append(cur.to, strings.Trim(strings.TrimSpace(line)[8:], "<>"))
			say("250 ok")
		case cmd == "DATA":
			say("354 end with .")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			cur.data = b.String()
			f.mu.Lock()
			f.mails = append(f.mails, cur)
			f.mu.Unlock()
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// selfSigned returns a server TLS config for 127.0.0.1 and a client config trusting it.
func selfSigned(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake smtp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}
