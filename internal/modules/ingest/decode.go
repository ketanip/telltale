package ingest

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Content decoding (spec 6.1, 6.3). Decoding is streaming: the raw body is wrapped in a counting reader
// (compressed limit), each decoder layer reads from the one below, and the output is wrapped in another
// counting reader (decompressed limit). Nothing is ever fully decompressed into memory.

// Decoder opens a decompressing reader over r.
type Decoder func(r io.Reader) (io.ReadCloser, error)

var (
	decodersMu sync.RWMutex
	decoders   = map[string]Decoder{
		"gzip":    newGzip,
		"x-gzip":  newGzip,
		"deflate": newDeflate,
	}
)

// RegisterDecoder adds a Content-Encoding decoder (br and zstd come from codecs_ext.go, see there).
func RegisterDecoder(name string, d Decoder) {
	decodersMu.Lock()
	defer decodersMu.Unlock()
	decoders[strings.ToLower(name)] = d
}

func lookupDecoder(name string) (Decoder, bool) {
	decodersMu.RLock()
	defer decodersMu.RUnlock()
	d, ok := decoders[name]
	return d, ok
}

const maxEncodingLayers = 2

var errUnsupportedEncoding = errors.New("unsupported content encoding")

// parseContentEncoding returns the encodings in the order they must be decoded (reverse of the header),
// without identity entries. An unknown name or more than two layers is errUnsupportedEncoding.
func parseContentEncoding(values []string) ([]string, error) {
	var names []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			n := strings.ToLower(strings.TrimSpace(part))
			if n == "" || n == "identity" {
				continue
			}
			if _, ok := lookupDecoder(n); !ok {
				return nil, errUnsupportedEncoding
			}
			names = append(names, n)
		}
	}
	if len(names) > maxEncodingLayers {
		return nil, errUnsupportedEncoding
	}
	for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
		names[i], names[j] = names[j], names[i]
	}
	return names, nil
}

// limitState records which limit (if any) cut a read short, so errors from decoders that do not wrap
// their source's error can still be classified.
type limitState struct {
	bodyTooLarge     bool
	envelopeTooLarge bool
	sourceErr        error // a non-EOF error from the raw body (client went away, read timeout)
}

var (
	errBodyTooLarge     = errors.New("body too large")
	errEnvelopeTooLarge = errors.New("envelope too large")
)

// countingReader fails with tooLarge once more than max bytes were read.
type countingReader struct {
	r        io.Reader
	n, max   int64
	tooLarge error
	flag     *bool
	srcErr   *error
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.n > c.max {
		return 0, c.tooLarge
	}
	// Never read more than one byte past the limit, so the excess is detected without large reads.
	if rem := c.max - c.n + 1; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		*c.flag = true
		return n, c.tooLarge
	}
	if err != nil && err != io.EOF && c.srcErr != nil && *c.srcErr == nil {
		*c.srcErr = err
	}
	return n, err
}

// decodeErrReader marks errors coming out of a decoder (other than EOF and the limit sentinels) as
// compression errors.
type decodeErrReader struct{ r io.Reader }

type compressionError struct{ err error }

func (e compressionError) Error() string { return "invalid compression: " + e.err.Error() }
func (e compressionError) Unwrap() error { return e.err }

func (d decodeErrReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if err != nil && err != io.EOF && !errors.Is(err, errBodyTooLarge) && !errors.Is(err, errEnvelopeTooLarge) {
		return n, compressionError{err}
	}
	return n, err
}

// bodyDecoder is the decoded body plus the state needed to classify errors.
type bodyDecoder struct {
	io.Reader
	state   *limitState
	closers []io.Closer
	encoded bool
}

func (b *bodyDecoder) Close() error {
	var errs []error
	for i := len(b.closers) - 1; i >= 0; i-- {
		errs = append(errs, b.closers[i].Close())
	}
	return errors.Join(errs...)
}

// newBodyDecoder builds the decoder chain over raw. encodings is the result of parseContentEncoding.
// When encodings is empty, the body is sniffed for gzip and zstd magic bytes. A decoder that fails to
// start (bad header) is a compressionError.
func newBodyDecoder(raw io.Reader, encodings []string, maxBody, maxEnvelope int64) (*bodyDecoder, error) {
	st := &limitState{}
	var r io.Reader = &countingReader{r: raw, max: maxBody, tooLarge: errBodyTooLarge, flag: &st.bodyTooLarge, srcErr: &st.sourceErr}
	bd := &bodyDecoder{state: st}
	if len(encodings) == 0 {
		br := bufio.NewReaderSize(r, 4096)
		r = br
		magic, _ := br.Peek(4)
		switch {
		case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
			encodings = []string{"gzip"}
		case len(magic) == 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd:
			if _, ok := lookupDecoder("zstd"); ok {
				encodings = []string{"zstd"}
			}
		}
	}
	for _, name := range encodings {
		dec, _ := lookupDecoder(name)
		rc, err := dec(r)
		if err != nil {
			_ = bd.Close()
			if st.bodyTooLarge {
				return nil, errBodyTooLarge
			}
			return nil, compressionError{err}
		}
		bd.closers = append(bd.closers, rc)
		r = decodeErrReader{rc}
		bd.encoded = true
	}
	bd.Reader = &countingReader{r: r, max: maxEnvelope, tooLarge: errEnvelopeTooLarge, flag: &st.envelopeTooLarge}
	return bd, nil
}

func newGzip(r io.Reader) (io.ReadCloser, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	zr.Multistream(true)
	return zr, nil
}

// newDeflate reads zlib (RFC 1950) and falls back to raw deflate (RFC 1951) when the first two bytes are
// not a valid zlib header.
func newDeflate(r io.Reader) (io.ReadCloser, error) {
	br := bufio.NewReaderSize(r, 512)
	h, err := br.Peek(2)
	if err == nil && isZlibHeader(h[0], h[1]) {
		return zlib.NewReader(br)
	}
	if err != nil && len(h) == 0 && err != io.EOF {
		return nil, fmt.Errorf("deflate: %w", err)
	}
	return flate.NewReader(br), nil
}

func isZlibHeader(cmf, flg byte) bool {
	return cmf&0x0f == 8 && cmf>>4 <= 7 && (uint16(cmf)<<8|uint16(flg))%31 == 0
}
