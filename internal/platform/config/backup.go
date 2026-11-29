package config

import (
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// Backup replica types.
const (
	ReplicaNone = ""     // backups off
	ReplicaS3   = "s3"   // Amazon S3 or an S3-compatible store (MinIO, Backblaze B2, Wasabi, Cloudflare R2, …)
	ReplicaFile = "file" // a directory: another disk, a mounted volume; also used by tests
)

// Backup holds the `backup:` section: continuous replication of the database with Litestream (D4, D26). Every
// key is optional; with `replica` empty there are no backups.
//
// Litestream copies every committed change from the write-ahead log to the replica about once a second and
// writes a full snapshot every snapshot_interval. A restore picks a snapshot and replays the changes after it,
// so any moment between the oldest kept snapshot and the last sync can be restored.
type Backup struct {
	// Replica is where backups go: "s3", "file", or empty for none.
	Replica string     `yaml:"replica"`
	S3      BackupS3   `yaml:"s3"`
	File    BackupFile `yaml:"file"`

	// SyncInterval is how often new changes are uploaded. It bounds what a lost server loses.
	SyncInterval time.Duration `yaml:"sync_interval"`
	// SnapshotInterval is how often a full copy of the database is written.
	SnapshotInterval time.Duration `yaml:"snapshot_interval"`
	// Retention is how long snapshots (and the changes after them) are kept: the point-in-time restore window.
	Retention time.Duration `yaml:"retention"`
	// VerifyInterval runs a test restore of the latest backup this often while the server runs (integrity
	// check and row counts); 0 turns it off. The test copy is written in data_dir and removed after.
	VerifyInterval time.Duration `yaml:"verify_interval"`

	Encryption BackupEncryption `yaml:"encryption"`
}

// BackupS3 is an S3 or S3-compatible bucket. Credentials come only from this file (D19): the AWS environment
// variables, shared config files and instance roles are never used for credentials.
type BackupS3 struct {
	Bucket string `yaml:"bucket"`
	// Path is the key prefix inside the bucket, e.g. "telltale/prod".
	Path string `yaml:"path"`
	// Region is required for AWS. With an endpoint it defaults to us-east-1.
	Region string `yaml:"region"`
	// Endpoint is the URL of an S3-compatible store, e.g. https://s3.eu-central-003.backblazeb2.com. Empty
	// means AWS.
	Endpoint string `yaml:"endpoint"`
	// ForcePathStyle uses https://endpoint/bucket/key instead of https://bucket.endpoint/key (MinIO needs it).
	ForcePathStyle bool `yaml:"force_path_style"`

	// The access key, inline or in a file (one of each pair). Files are read at start; relative paths are
	// relative to telltale.yml.
	AccessKeyID         string `yaml:"access_key_id"`
	AccessKeyIDFile     string `yaml:"access_key_id_file"`
	SecretAccessKey     string `yaml:"secret_access_key"`
	SecretAccessKeyFile string `yaml:"secret_access_key_file"`
}

// BackupFile is a directory replica.
type BackupFile struct {
	// Path is the replica directory; relative paths are relative to telltale.yml. It must not be inside
	// data_dir (a backup on the same disk does not survive the disk).
	Path string `yaml:"path"`
}

// BackupEncryption encrypts every backup file before it leaves the server (XChaCha20-Poly1305, D26). The key is
// 32 bytes written as 64 hex characters, inline or in a file (`telltale backup genkey <file>` makes one). Keep a
// copy somewhere other than this server: a restore is impossible without it.
type BackupEncryption struct {
	Key     string `yaml:"key"`
	KeyFile string `yaml:"key_file"`
}

// Backup defaults.
const (
	DefaultBackupSyncInterval     = time.Second
	DefaultBackupSnapshotInterval = 24 * time.Hour
	DefaultBackupRetention        = 7 * 24 * time.Hour
	DefaultBackupVerifyInterval   = 24 * time.Hour
	DefaultS3Region               = "us-east-1"
)

// DefaultBackup returns the backup defaults. Parse sets them before decoding because verify_interval: 0 (off) is
// a meaningful value.
func DefaultBackup() Backup {
	return Backup{
		SyncInterval:     DefaultBackupSyncInterval,
		SnapshotInterval: DefaultBackupSnapshotInterval,
		Retention:        DefaultBackupRetention,
		VerifyInterval:   DefaultBackupVerifyInterval,
	}
}

// Enabled reports whether a replica is configured.
func (b Backup) Enabled() bool { return b.Replica != ReplicaNone }

// Encrypted reports whether backup.encryption has a key.
func (b Backup) Encrypted() bool { return b.Encryption.Key != "" || b.Encryption.KeyFile != "" }

func (b *Backup) applyDefaults() {
	b.Replica = strings.ToLower(strings.TrimSpace(b.Replica))
	if b.Replica == "none" || b.Replica == "off" {
		b.Replica = ReplicaNone
	}
	s := &b.S3
	s.Bucket = strings.TrimSpace(s.Bucket)
	s.Path = strings.Trim(strings.TrimSpace(s.Path), "/")
	s.Region = strings.TrimSpace(s.Region)
	s.Endpoint = strings.TrimRight(strings.TrimSpace(s.Endpoint), "/")
	if s.Region == "" && s.Endpoint != "" {
		s.Region = DefaultS3Region
	}
	b.Encryption.Key = strings.TrimSpace(b.Encryption.Key)
	b.Encryption.KeyFile = strings.TrimSpace(b.Encryption.KeyFile)
}

func (b *Backup) validate() []error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	switch b.Replica {
	case ReplicaNone:
	case ReplicaS3:
		s := b.S3
		if s.Bucket == "" {
			add("backup.s3.bucket is required with backup.replica s3")
		}
		if s.Region == "" {
			add("backup.s3.region is required for AWS (or set backup.s3.endpoint for an S3-compatible store)")
		}
		if s.Endpoint != "" && !strings.HasPrefix(s.Endpoint, "https://") && !strings.HasPrefix(s.Endpoint, "http://") {
			add("backup.s3.endpoint %q must start with https:// (or http:// for a local test store)", s.Endpoint)
		}
		errs = append(errs, onePair("backup.s3.access_key_id", s.AccessKeyID, s.AccessKeyIDFile)...)
		errs = append(errs, onePair("backup.s3.secret_access_key", s.SecretAccessKey, s.SecretAccessKeyFile)...)
	case ReplicaFile:
		if strings.TrimSpace(b.File.Path) == "" {
			add("backup.file.path is required with backup.replica file")
		}
	default:
		add("backup.replica %q must be one of: s3, file (or empty for no backups)", b.Replica)
	}
	if b.SyncInterval < 100*time.Millisecond || b.SyncInterval > time.Hour {
		add("backup.sync_interval %s must be between 100ms and 1h", b.SyncInterval)
	}
	if b.SnapshotInterval < time.Minute || b.SnapshotInterval > 30*24*time.Hour {
		add("backup.snapshot_interval %s must be between 1m and 720h", b.SnapshotInterval)
	}
	if b.Retention < b.SnapshotInterval {
		add("backup.retention %s must be at least backup.snapshot_interval %s", b.Retention, b.SnapshotInterval)
	}
	if b.VerifyInterval != 0 && (b.VerifyInterval < time.Minute || b.VerifyInterval > 30*24*time.Hour) {
		add("backup.verify_interval %s must be 0 (off) or between 1m and 720h", b.VerifyInterval)
	}
	e := b.Encryption
	switch {
	case e.Key != "" && e.KeyFile != "":
		add("backup.encryption: set key or key_file, not both")
	case e.Key != "":
		if err := CheckBackupKey(e.Key); err != nil {
			add("backup.encryption.key: %v", err)
		}
	}
	return errs
}

// onePair checks that exactly one of an inline value and its *_file variant is set.
func onePair(name, inline, file string) []error {
	switch {
	case inline != "" && file != "":
		return []error{fmt.Errorf("%s: set %s or %s_file, not both", name, name, name)}
	case inline == "" && file == "":
		return []error{fmt.Errorf("%s (or %s_file) is required with backup.replica s3", name, name)}
	}
	return nil
}

// BackupKeySize is the size of the backup encryption key in bytes.
const BackupKeySize = 32

// CheckBackupKey reports whether s is a valid key: 64 hex characters.
func CheckBackupKey(s string) error {
	k, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(k) != BackupKeySize {
		return fmt.Errorf("must be %d hex characters (%d bytes); make one with `telltale backup genkey <file>`", 2*BackupKeySize, BackupKeySize)
	}
	return nil
}

// noteBackupCustomised lists backups without encryption in a mode whose default is encrypted backups (D29: the
// override is allowed, never silent). Called after validateCompliance, which resets the list.
func (c *Config) noteBackupCustomised() {
	mf, ok := ComplianceFloors(c.Compliance.Mode)
	if !ok || c.Compliance.Mode == ModeNone {
		return
	}
	if mf.BackupEncryptionRequired && c.Backup.Enabled() && !c.Backup.Encrypted() {
		c.Compliance.Customised = append(c.Compliance.Customised, "backup.encryption: off (mode default on)")
	}
}

// ResolvePath returns p as an absolute-or-given path: relative paths are taken from the folder of telltale.yml
// (or returned as given when the config was built with Parse). Empty stays empty.
func (c *Config) ResolvePath(p string) string {
	switch {
	case p == "", filepath.IsAbs(p), c.path == "":
		return p
	default:
		return filepath.Join(filepath.Dir(c.path), p)
	}
}
