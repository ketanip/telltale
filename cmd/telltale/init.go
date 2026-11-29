package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/ketanip/telltale/internal/platform/config"
)

// initConfig runs `telltale init`: a few questions, then telltale.yml (D19). Answers are read line by line from
// in, so tests and scripts can pipe them; an empty line or end of input takes the default shown in brackets.
func initConfig(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	path := fs.String("config", "", "where to write telltale.yml (default: next to the binary)")
	force := fs.Bool("force", false, "replace an existing file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %v", fs.Args())
	}
	target := *path
	if target == "" {
		p, err := config.DefaultPath()
		if err != nil {
			return err
		}
		target = p
	}
	target, _ = filepath.Abs(target)
	if _, err := os.Stat(target); err == nil && !*force {
		return fmt.Errorf("%s already exists: edit it, or run `telltale init --force` to replace it", target)
	}
	dir := filepath.Dir(target)

	p := &prompter{in: bufio.NewReader(in), out: out}
	fmt.Fprintf(out, "Telltale setup: this writes %s.\nPress Enter to accept the [default].\n\n", target)

	var a initAnswers
	for {
		raw := p.ask("Public address of this Telltale (domain or URL people and SDKs will use)", "localhost")
		u, err := normalizeURL(raw)
		if err == nil {
			a.URL = u
			break
		}
		fmt.Fprintf(out, "  %v\n", err)
		if p.eof {
			return err
		}
	}
	pu, _ := url.Parse(a.URL)
	host := pu.Hostname()

	defTLS := config.TLSOff
	if pu.Scheme == "https" {
		defTLS = config.TLSManual
		if isPublicName(host) {
			defTLS = config.TLSAuto
		}
	}
	fmt.Fprint(out, "\nHTTPS:\n"+
		"  auto    Telltale gets and renews a free Let's Encrypt certificate (ports 80 and 443 must be reachable)\n"+
		"  manual  you provide certificate and key files\n"+
		"  off     plain HTTP; a reverse proxy (Caddy, nginx, a load balancer) in front handles HTTPS\n")
	a.TLS = p.choose("HTTPS mode", []string{config.TLSAuto, config.TLSManual, config.TLSOff}, defTLS)
	switch a.TLS {
	case config.TLSAuto:
		if pu.Scheme != "https" {
			a.URL = "https://" + pu.Host
		}
		a.Email = p.ask("E-mail for Let's Encrypt expiry notices (optional)", "")
	case config.TLSManual:
		if pu.Scheme != "https" {
			a.URL = "https://" + pu.Host
		}
		a.CertFile = p.ask("Certificate file (PEM, full chain)", "/etc/telltale/tls.crt")
		a.KeyFile = p.ask("Private key file (PEM)", "/etc/telltale/tls.key")
	}

	defData := "data"
	if dir == "/etc/telltale" {
		defData = "/var/lib/telltale"
	}
	a.DataDir = p.ask("\nData folder for the database (a local disk, never NFS)", defData)

	fmt.Fprint(out, "\nCompliance mode (defaults you can override later; as is, no warranty, not certified: you alone are responsible for compliance):\n"+
		"  none    store events as sent      gdpr    scrub common PII, anonymise IPs\n"+
		"  hipaa   scrub all PII, drop IPs, require 2FA      strict  as hipaa, and remove more fields\n")
	a.Mode = p.choose("Compliance mode", config.ComplianceModes, config.ModeNone)

	fmt.Fprint(out, "\nBackups (continuous, with Litestream):\n"+
		"  s3    Amazon S3 or an S3-compatible store (Backblaze B2, Wasabi, MinIO, Cloudflare R2, …)\n"+
		"  file  a directory on another disk\n"+
		"  none  no backups for now (not recommended)\n")
	a.Replica = p.choose("Backup to", []string{config.ReplicaS3, config.ReplicaFile, "none"}, config.ReplicaS3)
	switch a.Replica {
	case config.ReplicaS3:
		a.Bucket = p.ask("Bucket", "")
		a.Prefix = p.ask("Path inside the bucket", "telltale")
		a.Endpoint = p.ask("Endpoint URL (empty for AWS S3)", "")
		defRegion := ""
		if a.Endpoint != "" {
			defRegion = config.DefaultS3Region
		}
		a.Region = p.ask("Region", defRegion)
		a.AccessKeyID = p.ask("Access key ID", "")
		a.SecretAccessKey = p.ask("Secret access key (stored in telltale.yml, which is created readable only by its owner)", "")
	case config.ReplicaFile:
		a.BackupPath = p.ask("Backup directory (on another disk than the data folder)", "/var/backups/telltale")
	}
	if a.Replica != "none" {
		a.Encrypt = p.yes("Encrypt backups before they leave this server? (you must keep the key safe)", true)
	}

	if a.Encrypt {
		keyPath := filepath.Join(dir, "backup.key")
		if _, err := os.Stat(keyPath); err == nil {
			fmt.Fprintf(out, "\nUsing the existing key %s.\n", keyPath)
		} else {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			fmt.Fprintln(out)
			if err := genKey(keyPath, out); err != nil {
				return err
			}
		}
		a.KeyFile2 = "backup.key"
	}

	raw, err := renderConfig(a)
	if err != nil {
		return err
	}
	if _, err := config.Parse(raw); err != nil {
		return fmt.Errorf("the answers do not make a valid config:\n%w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	fmt.Fprintf(out, "\nWrote %s (mode 0600).\n\nNext:\n", target)
	fmt.Fprintf(out, "  telltale doctor --config %s     check everything\n", target)
	fmt.Fprintf(out, "  telltale migrate --config %s    create the database\n", target)
	fmt.Fprintf(out, "  telltale serve --config %s      start (the first start prints the admin password once)\n", target)
	fmt.Fprintln(out, "More settings, all commented: telltale.example.yml. Install as a service: see Run as a service in the README.")
	return nil
}

type initAnswers struct {
	URL, TLS, Email, CertFile, KeyFile, DataDir, Mode string
	Replica, Bucket, Prefix, Endpoint, Region         string
	AccessKeyID, SecretAccessKey, BackupPath          string
	Encrypt                                           bool
	KeyFile2                                          string // backup key file, relative to telltale.yml
}

var configTemplate = template.Must(template.New("yml").Funcs(template.FuncMap{"q": strconv.Quote}).Parse(
	`# Telltale configuration, written by ` + "`telltale init`" + `. This file is the only source of configuration:
# no environment variables, no flags except --config. Every setting is described in telltale.example.yml.

# Public base URL: DSNs, links, cookies and CORS derive from it.
url: {{q .URL}}

# Database and uploaded files. Relative paths are relative to this file. Local disk only.
data_dir: {{q .DataDir}}

server:
  tls:
    mode: {{q .TLS}}
{{- if .Email}}
    email: {{q .Email}}
{{- end}}
{{- if .CertFile}}
    cert_file: {{q .CertFile}}
    key_file: {{q .KeyFile}}
{{- end}}
{{- if eq .TLS "off"}}
  # Behind a reverse proxy, list its address so X-Forwarded-For/-Proto are trusted, e.g. ["127.0.0.1/32"].
  trusted_proxies: []
{{- end}}

compliance:
  mode: {{q .Mode}}
{{if eq .Replica "none"}}
# Backups are off. Configure backup: (see telltale.example.yml) before storing data you cannot lose.
{{- else}}
# Continuous backups with Litestream. Check them with ` + "`telltale backup status`" + ` and ` + "`telltale backup verify`" + `.
backup:
  replica: {{q .Replica}}
{{- if eq .Replica "s3"}}
  s3:
    bucket: {{q .Bucket}}
    path: {{q .Prefix}}
{{- if .Endpoint}}
    endpoint: {{q .Endpoint}}
{{- end}}
{{- if .Region}}
    region: {{q .Region}}
{{- end}}
    access_key_id: {{q .AccessKeyID}}
    secret_access_key: {{q .SecretAccessKey}}
{{- else}}
  file:
    path: {{q .BackupPath}}
{{- end}}
{{- if .Encrypt}}
  # Keep a copy of this key OFF this server: without it no backup can be restored.
  encryption:
    key_file: {{q .KeyFile2}}
{{- end}}
{{- end}}
`))

func renderConfig(a initAnswers) ([]byte, error) {
	var b bytes.Buffer
	err := configTemplate.Execute(&b, a)
	return b.Bytes(), err
}

// normalizeURL turns "telltale.example.com" into https://telltale.example.com, "localhost" into
// http://localhost:7419, and checks full URLs.
func normalizeURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("an address is required")
	}
	if !strings.Contains(s, "://") {
		host := s
		if h, _, err := net.SplitHostPort(s); err == nil {
			host = h
		}
		if isPublicName(host) {
			s = "https://" + s
		} else {
			s = "http://" + s
			if !strings.Contains(strings.TrimPrefix(s, "http://"), ":") || strings.HasPrefix(host, "[") {
				s += ":" + config.DefaultPort
			}
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("%q is not a domain or an http(s) URL", s)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("%q must not have a path: Telltale is served from the root of its domain", s)
	}
	return u.Scheme + "://" + u.Host, nil
}

// isPublicName reports whether host looks like a public DNS name (not an IP, not localhost, has a dot).
func isPublicName(host string) bool {
	return net.ParseIP(strings.Trim(host, "[]")) == nil && host != "localhost" && strings.Contains(host, ".") &&
		!strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".localhost")
}

type prompter struct {
	in  *bufio.Reader
	out io.Writer
	eof bool
}

func (p *prompter) ask(q, def string) string {
	if def != "" {
		fmt.Fprintf(p.out, "%s [%s]: ", q, def)
	} else {
		fmt.Fprintf(p.out, "%s: ", q)
	}
	if p.eof {
		fmt.Fprintln(p.out)
		return def
	}
	line, err := p.in.ReadString('\n')
	if err != nil {
		p.eof = true
		if line == "" {
			fmt.Fprintln(p.out)
		}
	}
	if v := strings.TrimSpace(line); v != "" {
		return v
	}
	return def
}

func (p *prompter) choose(q string, options []string, def string) string {
	for {
		v := strings.ToLower(p.ask(q+" ("+strings.Join(options, "/")+")", def))
		if slices.Contains(options, v) {
			return v
		}
		fmt.Fprintf(p.out, "  please answer one of: %s\n", strings.Join(options, ", "))
		if p.eof {
			return def
		}
	}
}

func (p *prompter) yes(q string, def bool) bool {
	d := "Y/n"
	if !def {
		d = "y/N"
	}
	v := strings.ToLower(p.ask(q+" ("+d+")", ""))
	switch v {
	case "y", "yes":
		return true
	case "n", "no":
		return false
	}
	return def
}
