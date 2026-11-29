package backup

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/benbjohnson/litestream/file"
	"github.com/benbjohnson/litestream/s3"

	"github.com/ketanip/telltale/internal/platform/config"
)

// Options is the resolved backup configuration: secrets read from their files, paths made absolute.
type Options struct {
	Replica string // config.ReplicaS3 or config.ReplicaFile
	S3      S3Options
	// FilePath is the directory of a file replica.
	FilePath string

	SyncInterval     time.Duration
	SnapshotInterval time.Duration
	Retention        time.Duration
	VerifyInterval   time.Duration

	// Key is the 32-byte encryption key; nil means backups are not encrypted.
	Key []byte

	// DataDir holds the database, the backup lock and temporary verify copies.
	DataDir string
	// BusyTimeout is how long Litestream's connection waits for a lock (database.busy_timeout).
	BusyTimeout time.Duration
}

// S3Options is a resolved S3 replica.
type S3Options struct {
	Bucket, Path, Region, Endpoint string
	ForcePathStyle                 bool
	AccessKeyID, SecretAccessKey   string
}

// ErrNotConfigured is returned when backup.replica is empty.
var ErrNotConfigured = errors.New("backups are not configured: set backup.replica in telltale.yml (see telltale.example.yml)")

// FromConfig resolves cfg.Backup: it reads the *_file secrets and the key file. It returns ErrNotConfigured when
// backups are off.
func FromConfig(cfg *config.Config) (Options, error) {
	b := cfg.Backup
	if !b.Enabled() {
		return Options{}, ErrNotConfigured
	}
	o := Options{
		Replica:          b.Replica,
		SyncInterval:     b.SyncInterval,
		SnapshotInterval: b.SnapshotInterval,
		Retention:        b.Retention,
		VerifyInterval:   b.VerifyInterval,
		DataDir:          cfg.DataDir,
		BusyTimeout:      cfg.Database.BusyTimeout,
	}
	var errs []error
	read := func(name, inline, path string) string {
		if inline != "" {
			return inline
		}
		v, err := readSecret(cfg.ResolvePath(path))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s_file: %w", name, err))
		}
		return v
	}
	switch b.Replica {
	case config.ReplicaS3:
		s := b.S3
		o.S3 = S3Options{
			Bucket: s.Bucket, Path: s.Path, Region: s.Region, Endpoint: s.Endpoint, ForcePathStyle: s.ForcePathStyle,
			AccessKeyID:     read("backup.s3.access_key_id", s.AccessKeyID, s.AccessKeyIDFile),
			SecretAccessKey: read("backup.s3.secret_access_key", s.SecretAccessKey, s.SecretAccessKeyFile),
		}
	case config.ReplicaFile:
		p, err := filepath.Abs(cfg.ResolvePath(b.File.Path))
		if err != nil {
			errs = append(errs, err)
		}
		o.FilePath = p
		if inside(p, cfg.DataDir) {
			errs = append(errs, fmt.Errorf("backup.file.path %s is inside data_dir %s: a backup on the same disk does not survive the disk", p, cfg.DataDir))
		}
	}
	if b.Encrypted() {
		k := read("backup.encryption.key", b.Encryption.Key, b.Encryption.KeyFile)
		if k != "" {
			key, err := ParseKey(k)
			if err != nil {
				errs = append(errs, fmt.Errorf("backup.encryption: %w", err))
			}
			o.Key = key
		}
	}
	return o, errors.Join(errs...)
}

// ParseKey decodes a 64-hex-character key.
func ParseKey(s string) ([]byte, error) {
	if err := config.CheckBackupKey(s); err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimSpace(s))
}

func readSecret(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(raw))
	if v == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return v, nil
}

func inside(p, dir string) bool {
	d, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Describe returns a one-line, secret-free description of the replica, e.g. "s3://bucket/path (encrypted)".
func (o Options) Describe() string {
	var d string
	switch o.Replica {
	case config.ReplicaS3:
		d = "s3://" + o.S3.Bucket
		if o.S3.Path != "" {
			d += "/" + o.S3.Path
		}
		if o.S3.Endpoint != "" {
			d += " at " + o.S3.Endpoint
		}
	case config.ReplicaFile:
		d = "file://" + o.FilePath
	}
	if o.Key != nil {
		return d + " (encrypted)"
	}
	return d + " (not encrypted)"
}

// newClient builds the Litestream replica client, wrapped for encryption (or, without a key, with a guard that
// explains encrypted files). Credentials are always passed explicitly: with both keys set, Litestream never
// falls back to the AWS credential chain (environment variables, ~/.aws, instance roles).
func newClient(o Options) (litestream.ReplicaClient, error) {
	var c litestream.ReplicaClient
	switch o.Replica {
	case config.ReplicaS3:
		s := s3.NewReplicaClient()
		s.Bucket, s.Path, s.Region, s.Endpoint = o.S3.Bucket, o.S3.Path, o.S3.Region, o.S3.Endpoint
		s.ForcePathStyle = o.S3.ForcePathStyle
		if o.S3.AccessKeyID == "" || o.S3.SecretAccessKey == "" {
			return nil, errors.New("backup.s3: access_key_id and secret_access_key are required")
		}
		s.AccessKeyID, s.SecretAccessKey = o.S3.AccessKeyID, o.S3.SecretAccessKey
		c = s
	case config.ReplicaFile:
		if o.FilePath == "" {
			return nil, errors.New("backup.file.path is required")
		}
		c = file.NewReplicaClient(o.FilePath)
	default:
		return nil, ErrNotConfigured
	}
	if o.Key == nil {
		return plainGuardClient{c}, nil
	}
	return newEncryptedClient(c, o.Key)
}
