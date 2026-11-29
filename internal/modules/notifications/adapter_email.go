package notifications

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
)

// ErrEmailOff is returned when no SMTP server is configured (notifications.smtp.host).
var ErrEmailOff = errors.New("notifications: e-mail is not configured (notifications.smtp in telltale.yml)")

// emailAdapter sends through the SMTP server of telltale.yml (notifications.smtp) with STARTTLS, implicit TLS
// or (localhost relays only) plain SMTP. It uses net/smtp; no third-party mail library.
type emailAdapter struct {
	smtp     config.SMTP
	password string
	tls      *tls.Config
	clock    clock.Clock
}

func newEmail(e Env) *emailAdapter {
	return &emailAdapter{smtp: e.Config.SMTP, password: e.SMTPPassword, tls: e.TLS, clock: e.clock()}
}

func (a *emailAdapter) Kind() string { return KindEmail }

func (a *emailAdapter) Schema() Schema {
	return Schema{Kind: KindEmail, Label: "E-mail", Description: "Sends e-mail through the SMTP server set in telltale.yml (notifications.smtp).",
		Fields: []SchemaField{{Key: "to", Label: "Recipients", Type: FieldEmails, Required: true, MaxLength: 2000,
			Help: "One or more addresses, separated by commas.", Placeholder: "oncall@example.com, team@example.com"}}}
}

func (a *emailAdapter) Validate(s Settings) error { return checkRequired(a.Schema(), s) }

// Send implements Adapter.
func (a *emailAdapter) Send(ctx context.Context, s Settings, m Message) (Result, error) {
	if a.smtp.Host == "" {
		return Result{}, Permanent(ErrEmailOff)
	}
	to, err := parseAddressList(s["to"])
	if err != nil {
		return Result{}, Permanent(err)
	}
	subject, text, html, err := renderEmail(m)
	if err != nil {
		return Result{}, Permanent(err)
	}
	from, err := mail.ParseAddress(a.smtp.From)
	if err != nil {
		return Result{}, Permanent(fmt.Errorf("notifications.smtp.from: %w", err))
	}
	msg, err := buildMIME(from, to, subject, text, html, m, a.clock.Now())
	if err != nil {
		return Result{}, Permanent(err)
	}
	return a.deliver(ctx, from.Address, to, msg)
}

func (a *emailAdapter) tlsConfig() *tls.Config {
	if a.tls != nil {
		c := a.tls.Clone()
		if c.ServerName == "" {
			c.ServerName = a.smtp.Host
		}
		return c
	}
	return &tls.Config{ServerName: a.smtp.Host, MinVersion: tls.VersionTLS12}
}

func (a *emailAdapter) deliver(ctx context.Context, from string, to []string, msg []byte) (res Result, err error) {
	addr := net.JoinHostPort(a.smtp.Host, strconv.Itoa(a.smtp.Port))
	deadline := time.Now().Add(a.smtp.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dialer := &net.Dialer{Deadline: deadline}
	var conn net.Conn
	if a.smtp.Security == config.SMTPTLS {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: a.tlsConfig()}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return Result{}, fmt.Errorf("smtp connect: %w", err)
	}
	_ = conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, a.smtp.Host)
	if err != nil {
		_ = conn.Close()
		return smtpResult(err, "smtp greeting")
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return smtpResult(err, "smtp EHLO")
	}
	if a.smtp.Security == config.SMTPStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return Result{}, Permanent(errors.New("smtp server does not offer STARTTLS (set notifications.smtp.security)"))
		}
		if err := c.StartTLS(a.tlsConfig()); err != nil {
			return smtpResult(err, "smtp STARTTLS")
		}
	}
	if a.smtp.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return Result{}, Permanent(errors.New("smtp server does not offer AUTH"))
		}
		if err := c.Auth(smtp.PlainAuth("", a.smtp.Username, a.password, a.smtp.Host)); err != nil {
			return smtpResult(err, "smtp AUTH")
		}
	}
	if err := c.Mail(from); err != nil {
		return smtpResult(err, "smtp MAIL FROM")
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return smtpResult(err, "smtp RCPT TO")
		}
	}
	w, err := c.Data()
	if err != nil {
		return smtpResult(err, "smtp DATA")
	}
	if _, err := w.Write(msg); err != nil {
		return Result{}, fmt.Errorf("smtp DATA: %w", err)
	}
	if err := w.Close(); err != nil {
		return smtpResult(err, "smtp DATA")
	}
	_ = c.Quit()
	return Result{Code: 250}, nil
}

// smtpResult maps an SMTP reply: 5xx is permanent, 4xx and network errors are retried.
func smtpResult(err error, step string) (Result, error) {
	var te *textproto.Error
	if errors.As(err, &te) {
		e := fmt.Errorf("%s: %d %s", step, te.Code, oneLine(te.Msg))
		if te.Code >= 500 {
			return Result{Code: te.Code}, Permanent(e)
		}
		return Result{Code: te.Code}, e
	}
	return Result{}, fmt.Errorf("%s: %w", step, err)
}

func buildMIME(from *mail.Address, to []string, subject, text, html string, m Message, now time.Time) ([]byte, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	host := "telltale.invalid"
	if i := strings.LastIndexByte(from.Address, '@'); i >= 0 {
		host = from.Address[i+1:]
	}
	rnd := make([]byte, 8)
	_, _ = rand.Read(rnd)
	h := []string{
		"From: " + from.String(),
		"To: " + strings.Join(to, ", "),
		"Subject: " + mime.QEncoding.Encode("utf-8", subject),
		"Date: " + now.UTC().Format(time.RFC1123Z),
		fmt.Sprintf("Message-ID: <%d.%s@%s>", m.DeliveryID, hex.EncodeToString(rnd), host),
		"MIME-Version: 1.0",
		"Auto-Submitted: auto-generated",
		"X-Auto-Response-Suppress: All",
		"X-Telltale-Event: " + sanitizeHeader(m.Event),
		"Content-Type: multipart/alternative; boundary=" + mw.Boundary(),
	}
	buf.WriteString(strings.Join(h, "\r\n") + "\r\n\r\n")
	for _, part := range []struct{ ctype, body string }{{"text/plain; charset=utf-8", text}, {"text/html; charset=utf-8", html}} {
		pw, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {part.ctype}, "Content-Transfer-Encoding": {"quoted-printable"}})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(pw)
		if _, err := qp.Write([]byte(part.body)); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func sanitizeHeader(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, s)
}
