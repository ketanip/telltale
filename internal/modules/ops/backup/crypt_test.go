package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// testKey is a made-up key for tests only.
var testKey = bytes.Repeat([]byte{0x42}, 32)

// fakeLTX returns a byte slice that starts with a valid LTX header (the file client parses it) followed by body
// bytes. The body is not valid LTX; the encryption layer does not care.
func fakeLTX(t *testing.T, body int) []byte {
	t.Helper()
	h := ltx.Header{Version: ltx.Version, PageSize: 4096, Commit: 1, MinTXID: 1, MaxTXID: 1, Timestamp: 1_700_000_000_000}
	hb, err := h.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, body)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return append(hb, b...)
}

func TestEncryptedClientRoundTrip(t *testing.T) {
	ctx := context.Background()
	for _, body := range []int{0, 1, encChunk - 1, encChunk, encChunk + 1, 3*encChunk + 17} {
		dir := t.TempDir()
		inner := file.NewReplicaClient(dir)
		c, err := newEncryptedClient(inner, testKey)
		if err != nil {
			t.Fatal(err)
		}
		c.SetLogger(slog.Default())
		plain := fakeLTX(t, body)
		info, err := c.WriteLTXFile(ctx, 0, 1, 1, bytes.NewReader(plain))
		if err != nil {
			t.Fatalf("body %d: write: %v", body, err)
		}
		if info.Size != int64(len(plain)) {
			t.Fatalf("body %d: write info size %d, want %d", body, info.Size, len(plain))
		}
		// The stored file is encrypted: the body bytes do not appear in it.
		stored, err := os.ReadFile(inner.LTXFilePath(0, 1, 1))
		if err != nil {
			t.Fatal(err)
		}
		if body > 64 && bytes.Contains(stored, plain[ltx.HeaderSize:ltx.HeaderSize+64]) {
			t.Fatalf("body %d: plain bytes found in the stored file", body)
		}
		if got := plainSize(int64(len(stored))); got != int64(len(plain)) {
			t.Fatalf("body %d: plainSize(%d) = %d, want %d", body, len(stored), got, len(plain))
		}
		it, err := c.LTXFiles(ctx, 0, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		if !it.Next() || it.Item().Size != int64(len(plain)) {
			t.Fatalf("body %d: listing does not report the plain size", body)
		}
		_ = it.Close()

		rc, err := c.OpenLTXFile(ctx, 0, 1, 1, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("body %d: read back %d bytes (err %v), want %d equal bytes", body, len(got), err, len(plain))
		}
		// Ranges, as Litestream's resumable reader and page index lookups ask for them.
		for _, r := range [][2]int64{{0, ltx.HeaderSize}, {50, 10}, {int64(len(plain)) / 2, 0}, {int64(len(plain)), 0}} {
			rc, err := c.OpenLTXFile(ctx, 0, 1, 1, r[0], r[1])
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(rc)
			_ = rc.Close()
			want := plain[r[0]:]
			if r[1] > 0 && int64(len(want)) > r[1] {
				want = want[:r[1]]
			}
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("body %d range %v: got %d bytes (err %v), want %d", body, r, len(got), err, len(want))
			}
		}
	}
}

func TestEncryptedClientDetectsTampering(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	inner := file.NewReplicaClient(dir)
	c, _ := newEncryptedClient(inner, testKey)
	plain := fakeLTX(t, 2*encChunk+5)
	if _, err := c.WriteLTXFile(ctx, 0, 1, 1, bytes.NewReader(plain)); err != nil {
		t.Fatal(err)
	}
	path := inner.LTXFilePath(0, 1, 1)
	orig, _ := os.ReadFile(path)

	readAll := func() error {
		rc, err := c.OpenLTXFile(ctx, 0, 1, 1, 0, 0)
		if err != nil {
			return err
		}
		defer func() { _ = rc.Close() }()
		_, err = io.ReadAll(rc)
		return err
	}
	cases := map[string]func([]byte) []byte{
		"flipped body byte":   func(b []byte) []byte { b[len(b)-40] ^= 1; return b },
		"flipped header byte": func(b []byte) []byte { b[60] ^= 1; return b },
		"cut at chunk border": func(b []byte) []byte {
			return b[:ltx.HeaderSize+encHeaderLen+encChunk+encTag]
		},
		"cut mid chunk": func(b []byte) []byte { return b[:len(b)-3] },
	}
	for name, mutate := range cases {
		b := mutate(bytes.Clone(orig))
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := readAll(); err == nil {
			t.Errorf("%s: read succeeded, want a decryption error", name)
		}
	}

	// Wrong key.
	_ = os.WriteFile(path, orig, 0o600)
	wrong, _ := newEncryptedClient(inner, bytes.Repeat([]byte{0x24}, 32))
	rc, err := wrong.OpenLTXFile(ctx, 0, 1, 1, 0, 0)
	if err == nil {
		_, err = io.ReadAll(rc)
		_ = rc.Close()
	}
	if err == nil {
		t.Fatal("wrong key decrypted the file")
	}

	// No key: a clear error instead of an LTX decode failure.
	guard := plainGuardClient{inner}
	if _, err := guard.OpenLTXFile(ctx, 0, 1, 1, 0, 0); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("no key: err = %v, want ErrEncrypted", err)
	}
}

func TestEncryptedClientRejectsPlainFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	inner := file.NewReplicaClient(dir)
	plain := fakeLTX(t, 300)
	if _, err := inner.WriteLTXFile(ctx, 0, 1, 1, bytes.NewReader(plain)); err != nil {
		t.Fatal(err)
	}
	c, _ := newEncryptedClient(inner, testKey)
	if _, err := c.OpenLTXFile(ctx, 0, 1, 1, 0, 0); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("err = %v, want ErrNotEncrypted", err)
	}
	// A plain client reads it through the guard unchanged.
	rc, err := plainGuardClient{inner}.OpenLTXFile(ctx, 0, 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, plain) {
		t.Fatal("guard changed a plain file")
	}
	if _, err := os.Stat(filepath.Join(dir, "ltx")); err != nil {
		t.Fatal(err)
	}
}
