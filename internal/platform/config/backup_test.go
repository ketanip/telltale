package config

import (
	"slices"
	"strings"
	"testing"
)

func TestBackupDefaultsAndValidation(t *testing.T) {
	cfg, err := Parse([]byte("url: https://telltale.example.com\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Backup.Enabled() || cfg.Backup.VerifyInterval != DefaultBackupVerifyInterval || cfg.Backup.Retention != DefaultBackupRetention {
		t.Fatalf("defaults = %+v", cfg.Backup)
	}

	ok := map[string]string{
		"s3 aws":               "backup: {replica: s3, s3: {bucket: b, region: eu-west-1, access_key_id: MADEUP, secret_access_key: made-up}}",
		"s3 compatible, files": "backup: {replica: s3, s3: {bucket: b, endpoint: 'https://s3.example.test', access_key_id_file: k, secret_access_key_file: s}}",
		"file + key":           "backup: {replica: file, file: {path: /srv/backups}, encryption: {key: '" + strings.Repeat("0f", 32) + "'}}",
		"verify off":           "backup: {replica: file, file: {path: /srv/backups}, verify_interval: 0s}",
		"none spelled out":     "backup: {replica: none}",
	}
	for name, y := range ok {
		if _, err := Parse([]byte("url: https://telltale.example.com\n" + y + "\n")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	cfg, _ = Parse([]byte("url: https://x.example.com\nbackup: {replica: s3, s3: {bucket: b, endpoint: 'https://s3.example.test', access_key_id: a, secret_access_key: s}, verify_interval: 0s}\n"))
	if cfg.Backup.S3.Region != DefaultS3Region || cfg.Backup.VerifyInterval != 0 {
		t.Fatalf("endpoint default region / verify off: %+v", cfg.Backup)
	}

	bad := map[string][2]string{
		"unknown replica": {"backup: {replica: gcs}", "backup.replica"},
		"no bucket":       {"backup: {replica: s3, s3: {region: r, access_key_id: a, secret_access_key: s}}", "backup.s3.bucket"},
		"no region":       {"backup: {replica: s3, s3: {bucket: b, access_key_id: a, secret_access_key: s}}", "backup.s3.region"},
		"no secret":       {"backup: {replica: s3, s3: {bucket: b, region: r, access_key_id: a}}", "backup.s3.secret_access_key"},
		"both key forms":  {"backup: {replica: s3, s3: {bucket: b, region: r, access_key_id: a, access_key_id_file: f, secret_access_key: s}}", "not both"},
		"no file path":    {"backup: {replica: file}", "backup.file.path"},
		"short key":       {"backup: {replica: file, file: {path: /x}, encryption: {key: abcd}}", "64 hex"},
		"key and file":    {"backup: {replica: file, file: {path: /x}, encryption: {key: abcd, key_file: k}}", "not both"},
		"retention":       {"backup: {replica: file, file: {path: /x}, snapshot_interval: 48h, retention: 24h}", "backup.retention"},
		"verify too fast": {"backup: {replica: file, file: {path: /x}, verify_interval: 1s}", "backup.verify_interval"},
		"sync too slow":   {"backup: {replica: file, file: {path: /x}, sync_interval: 2h}", "backup.sync_interval"},
		"http endpoint?":  {"backup: {replica: s3, s3: {bucket: b, endpoint: s3.example.test, access_key_id: a, secret_access_key: s}}", "backup.s3.endpoint"},
	}
	for name, c := range bad {
		_, err := Parse([]byte("url: https://telltale.example.com\n" + c[0] + "\n"))
		if err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, c[1])
		}
	}
}

func TestBackupEncryptionCompliance(t *testing.T) {
	plain := "backup: {replica: file, file: {path: /srv/backups}}\n"
	enc := "backup: {replica: file, file: {path: /srv/backups}, encryption: {key_file: /etc/telltale/backup.key}}\n"
	for _, mode := range []string{ModeGDPR, ModeHIPAA, ModeStrict} {
		cfg, err := Parse([]byte("url: https://x.example.com\ncompliance: {mode: " + mode + "}\nauth: {require_2fa: true}\n" + plain))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(cfg.Compliance.Customised, "backup.encryption: off (mode default on)") {
			t.Errorf("%s: unencrypted backups not listed as customised: %v", mode, cfg.Compliance.Customised)
		}
		cfg, _ = Parse([]byte("url: https://x.example.com\ncompliance: {mode: " + mode + "}\n" + enc))
		for _, c := range cfg.Compliance.Customised {
			if strings.HasPrefix(c, "backup.") {
				t.Errorf("%s: encrypted backups listed as customised: %s", mode, c)
			}
		}
	}
	cfg, _ := Parse([]byte("url: https://x.example.com\n" + plain))
	if len(cfg.Compliance.Customised) != 0 {
		t.Errorf("mode none lists %v", cfg.Compliance.Customised)
	}
}
