package backup

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
	"golang.org/x/crypto/chacha20poly1305"
)

// Encrypted LTX files (D26). Litestream v0.5 dropped its age encryption, so Telltale encrypts each LTX file itself
// in a ReplicaClient wrapper, before the bytes reach S3 or the file replica:
//
//	[LTX header, 100 bytes, plain] [magic "TTLTXE01"] [16-byte random nonce prefix] [chunk]...
//	chunk = XChaCha20-Poly1305(64 KiB of the rest of the LTX file), the last chunk may be shorter (or empty)
//
// The header stays readable because the replica clients parse it to learn the file's timestamp; it holds only
// positions, sizes, checksums and the time (no row data). It is the additional data of every chunk, so it cannot
// be changed without failing decryption. The nonce of chunk i is prefix || uint64(i), with the top bit set on the
// last chunk, so reordering, dropping or truncating chunks also fails. Litestream asks for byte ranges and file
// sizes of the plain LTX file; the wrapper reports plain sizes and decrypts from the start to serve a range.

const (
	encMagic     = "TTLTXE01"
	encPrefixLen = 16
	encHeaderLen = len(encMagic) + encPrefixLen // after the plain LTX header
	encChunk     = 64 << 10
	encTag       = chacha20poly1305.Overhead
	encLastFlag  = uint64(1) << 63
)

// ErrEncrypted is returned when a replica holds encrypted files and no key is configured.
var ErrEncrypted = errors.New("the backup is encrypted: set backup.encryption.key_file (or key) to the key it was written with")

// ErrNotEncrypted is returned when a key is configured but the replica holds plain files.
var ErrNotEncrypted = errors.New("the backup is not encrypted but backup.encryption is set: remove the key to read it, or use a new backup path for encrypted backups")

// encryptedClient encrypts LTX files on write and decrypts them on read.
type encryptedClient struct {
	inner litestream.ReplicaClient
	aead  cipher.AEAD
}

func newEncryptedClient(inner litestream.ReplicaClient, key []byte) (*encryptedClient, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("backup encryption key: %w", err)
	}
	return &encryptedClient{inner: inner, aead: aead}, nil
}

func (c *encryptedClient) Type() string                   { return c.inner.Type() }
func (c *encryptedClient) Init(ctx context.Context) error { return c.inner.Init(ctx) }
func (c *encryptedClient) SetLogger(l *slog.Logger)       { c.inner.SetLogger(l) }
func (c *encryptedClient) DeleteAll(ctx context.Context) error {
	return c.inner.DeleteAll(ctx)
}
func (c *encryptedClient) DeleteLTXFiles(ctx context.Context, a []*ltx.FileInfo) error {
	return c.inner.DeleteLTXFiles(ctx, a)
}

func (c *encryptedClient) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	it, err := c.inner.LTXFiles(ctx, level, seek, useMetadata)
	if err != nil {
		return nil, err
	}
	return &plainSizeIterator{FileIterator: it}, nil
}

func (c *encryptedClient) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	hdr := make([]byte, ltx.HeaderSize)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, fmt.Errorf("read ltx header: %w", err)
	}
	prefix := make([]byte, encPrefixLen)
	if _, err := rand.Read(prefix); err != nil {
		return nil, err
	}
	head := append(append(append([]byte{}, hdr...), encMagic...), prefix...)
	er := &encryptReader{aead: c.aead, src: r, hdr: hdr, prefix: prefix}
	info, err := c.inner.WriteLTXFile(ctx, level, minTXID, maxTXID, io.MultiReader(bytes.NewReader(head), er))
	if err != nil {
		return nil, err
	}
	if er.err != nil {
		return nil, er.err
	}
	out := *info
	out.Size = int64(ltx.HeaderSize) + er.plain
	return &out, nil
}

func (c *encryptedClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	rc, err := c.inner.OpenLTXFile(ctx, level, minTXID, maxTXID, 0, 0)
	if err != nil {
		return nil, err
	}
	head := make([]byte, ltx.HeaderSize+encHeaderLen)
	if n, err := io.ReadFull(rc, head); err != nil {
		_ = rc.Close()
		if n >= ltx.HeaderSize && (errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)) {
			return nil, ErrNotEncrypted
		}
		return nil, fmt.Errorf("read encrypted ltx header: %w", err)
	}
	hdr := head[:ltx.HeaderSize]
	if string(head[ltx.HeaderSize:ltx.HeaderSize+len(encMagic)]) != encMagic {
		_ = rc.Close()
		return nil, ErrNotEncrypted
	}
	dr := &decryptReader{aead: c.aead, src: rc, hdr: hdr, prefix: head[ltx.HeaderSize+len(encMagic):]}
	var r io.Reader = io.MultiReader(bytes.NewReader(hdr), dr)
	if offset > 0 {
		if _, err := io.CopyN(io.Discard, r, offset); err != nil {
			_ = rc.Close()
			return nil, fmt.Errorf("seek in encrypted ltx file: %w", err)
		}
	}
	if size > 0 {
		r = io.LimitReader(r, size)
	}
	return readCloser{Reader: r, Closer: rc}, nil
}

// plainSize converts the stored (encrypted) size of a file to the size of the plain LTX file.
func plainSize(stored int64) int64 {
	body := stored - int64(ltx.HeaderSize) - int64(encHeaderLen)
	if body < encTag {
		return stored // not an encrypted file; reading it reports ErrNotEncrypted
	}
	full := int64(encChunk + encTag)
	n := (body + full - 1) / full
	return int64(ltx.HeaderSize) + body - n*encTag
}

type plainSizeIterator struct{ ltx.FileIterator }

func (it *plainSizeIterator) Item() *ltx.FileInfo {
	info := it.FileIterator.Item()
	if info == nil {
		return nil
	}
	out := *info
	out.Size = plainSize(info.Size)
	return &out
}

func nonce(prefix []byte, i uint64, last bool) []byte {
	n := make([]byte, chacha20poly1305.NonceSizeX)
	copy(n, prefix)
	if last {
		i |= encLastFlag
	}
	binary.BigEndian.PutUint64(n[encPrefixLen:], i)
	return n
}

// encryptReader yields the encrypted chunks of src. It reads one byte ahead to know which chunk is the last.
type encryptReader struct {
	aead   cipher.AEAD
	src    io.Reader
	hdr    []byte
	prefix []byte

	buf   []byte // encrypted bytes not yet returned
	carry []byte // byte read ahead
	i     uint64
	done  bool
	plain int64
	err   error
}

func (e *encryptReader) Read(p []byte) (int, error) {
	for len(e.buf) == 0 {
		if e.done {
			return 0, io.EOF
		}
		if err := e.next(); err != nil {
			e.err = err
			return 0, err
		}
	}
	n := copy(p, e.buf)
	e.buf = e.buf[n:]
	return n, nil
}

func (e *encryptReader) next() error {
	chunk := make([]byte, encChunk)
	n := copy(chunk, e.carry)
	e.carry = nil
	m, err := io.ReadFull(e.src, chunk[n:])
	n += m
	last := false
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		last = true
	case err != nil:
		return err
	default: // chunk full: is there more?
		var one [1]byte
		k, err := io.ReadFull(e.src, one[:])
		switch {
		case k == 1:
			e.carry = []byte{one[0]}
		case errors.Is(err, io.EOF):
			last = true
		default:
			return err
		}
	}
	e.buf = e.aead.Seal(nil, nonce(e.prefix, e.i, last), chunk[:n], e.hdr)
	e.plain += int64(n)
	e.i++
	e.done = last
	return nil
}

// decryptReader yields the plain bytes of the encrypted chunks in src.
type decryptReader struct {
	aead   cipher.AEAD
	src    io.Reader
	hdr    []byte
	prefix []byte

	buf   []byte
	carry []byte
	i     uint64
	done  bool
}

func (d *decryptReader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.done {
			return 0, io.EOF
		}
		if err := d.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}

func (d *decryptReader) next() error {
	chunk := make([]byte, encChunk+encTag)
	n := copy(chunk, d.carry)
	d.carry = nil
	m, err := io.ReadFull(d.src, chunk[n:])
	n += m
	last := false
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		last = true
	case err != nil:
		return err
	default:
		var one [1]byte
		k, err := io.ReadFull(d.src, one[:])
		switch {
		case k == 1:
			d.carry = []byte{one[0]}
		case errors.Is(err, io.EOF):
			last = true
		default:
			return err
		}
	}
	out, err := d.aead.Open(nil, nonce(d.prefix, d.i, last), chunk[:n], d.hdr)
	if err != nil {
		return errors.New("backup file cannot be decrypted: wrong backup.encryption key, or the file was changed or cut short")
	}
	d.buf = out
	d.i++
	d.done = last
	return nil
}

// plainGuardClient wraps a client used without a key and reports ErrEncrypted, instead of an LTX decoding
// error, when the replica holds encrypted files.
type plainGuardClient struct {
	litestream.ReplicaClient
}

func (c plainGuardClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	rc, err := c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
	if err != nil || offset != 0 || (size > 0 && size < int64(ltx.HeaderSize+len(encMagic))) {
		return rc, err
	}
	head := make([]byte, ltx.HeaderSize+len(encMagic))
	n, rerr := io.ReadFull(rc, head)
	if rerr == nil && string(head[ltx.HeaderSize:]) == encMagic {
		_ = rc.Close()
		return nil, ErrEncrypted
	}
	return readCloser{Reader: io.MultiReader(bytes.NewReader(head[:n]), rc), Closer: rc}, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}
