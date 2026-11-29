package ingest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
)

// Streaming envelope parser (spec 5.1). It reads one header line, then item frames, from an already
// decoded body. Only payloads the caller asks to keep are buffered, each up to a caller-given limit; all
// other payload bytes are discarded while streaming.

// FrameError is a framing problem: the whole envelope is rejected (400, or 413 for too many items).
type FrameError struct {
	Status int
	Detail string
}

func (e *FrameError) Error() string { return e.Detail }

func frameErr(detail string) error { return &FrameError{Status: 400, Detail: detail} }

// ReadError wraps an error from the underlying reader (decoder, limit, client I/O).
type ReadError struct{ Err error }

func (e *ReadError) Error() string { return "read envelope: " + e.Err.Error() }
func (e *ReadError) Unwrap() error { return e.Err }

// Fixed detail strings (spec 11: never echo input).
const (
	detailEmptyEnvelope     = "empty envelope"
	detailInvalidHeader     = "invalid envelope header"
	detailHeaderTooLarge    = "envelope header too large"
	detailInvalidItemHeader = "invalid item header"
	detailItemHeaderTooBig  = "item header too large"
	detailInvalidLength     = "invalid item length"
	detailLengthBeyondEnd   = "item length beyond end of envelope"
	detailTooManyItems      = "too many items"
)

// ParseLimits bound the parser.
type ParseLimits struct {
	MaxHeader     int // envelope header line (64 KiB)
	MaxItemHeader int // item header line (16 KiB)
	MaxItems      int // item headers per envelope (1,000)
}

// DefaultParseLimits are the spec 6.2 limits.
func DefaultParseLimits() ParseLimits {
	return ParseLimits{MaxHeader: 64 << 10, MaxItemHeader: 16 << 10, MaxItems: 1000}
}

// EnvelopeHeader is the parsed first line. Raw keeps every field (unknown ones included).
type EnvelopeHeader struct {
	Raw map[string]json.RawMessage
}

// ItemHeader is one parsed item header line.
type ItemHeader struct {
	Type      string
	Length    int64 // -1 when absent
	HasLength bool
	Raw       map[string]json.RawMessage
}

// Item is one framed item.
type Item struct {
	Header   ItemHeader
	Payload  []byte // buffered payload, nil when not kept or too large
	Size     int64  // payload size in bytes (counted even when discarded)
	Kept     bool   // the caller asked to buffer it
	TooLarge bool   // the caller asked to buffer it, but Size exceeded the caller's limit
}

// BufferPolicy tells the parser, per item header, whether to buffer the payload and up to how many bytes.
// Returning max < 0 discards the payload.
type BufferPolicy func(h ItemHeader) (max int64)

// Parser is a streaming envelope parser. Not safe for concurrent use.
type Parser struct {
	r       *bufio.Reader
	lim     ParseLimits
	items   int
	line    []byte
	started bool
	header  EnvelopeHeader
}

// NewParser returns a parser over the decoded envelope body.
func NewParser(r io.Reader, lim ParseLimits) *Parser {
	if lim.MaxHeader <= 0 || lim.MaxItemHeader <= 0 || lim.MaxItems <= 0 {
		d := DefaultParseLimits()
		if lim.MaxHeader <= 0 {
			lim.MaxHeader = d.MaxHeader
		}
		if lim.MaxItemHeader <= 0 {
			lim.MaxItemHeader = d.MaxItemHeader
		}
		if lim.MaxItems <= 0 {
			lim.MaxItems = d.MaxItems
		}
	}
	return &Parser{r: bufio.NewReaderSize(r, 32<<10), lim: lim}
}

var errLineTooLong = errors.New("line too long")

// readLine reads one line without its '\n' (and without a '\r' right before it). eof is true when the
// body ended before a '\n'. A line longer than max returns errLineTooLong.
func (p *Parser) readLine(max int) (line []byte, eof bool, err error) {
	p.line = p.line[:0]
	for {
		chunk, err := p.r.ReadSlice('\n')
		if len(p.line)+len(chunk) > max+2 { // +2: room for "\r\n"
			return nil, false, errLineTooLong
		}
		p.line = append(p.line, chunk...)
		switch {
		case err == nil:
			l := p.line[:len(p.line)-1]
			l = bytes.TrimSuffix(l, []byte{'\r'})
			if len(l) > max {
				return nil, false, errLineTooLong
			}
			return l, false, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == io.EOF:
			l := bytes.TrimSuffix(p.line, []byte{'\r'})
			if len(l) > max {
				return nil, false, errLineTooLong
			}
			return l, true, nil
		default:
			return nil, false, &ReadError{err}
		}
	}
}

// Header parses the envelope header. It must be called once, before Next.
func (p *Parser) Header() (EnvelopeHeader, error) {
	if p.started {
		return p.header, nil
	}
	p.started = true
	if _, err := p.r.Peek(1); err != nil {
		if err == io.EOF {
			return EnvelopeHeader{}, frameErr(detailEmptyEnvelope)
		}
		return EnvelopeHeader{}, &ReadError{err}
	}
	line, _, err := p.readLine(p.lim.MaxHeader)
	if err != nil {
		if errors.Is(err, errLineTooLong) {
			return EnvelopeHeader{}, frameErr(detailHeaderTooLarge)
		}
		return EnvelopeHeader{}, err
	}
	raw, ok := parseObject(line)
	if !ok {
		return EnvelopeHeader{}, frameErr(detailInvalidHeader)
	}
	p.header = EnvelopeHeader{Raw: raw}
	return p.header, nil
}

// parseObject decodes a JSON object line. It rejects non-objects and trailing data.
func parseObject(line []byte) (map[string]json.RawMessage, bool) {
	t := bytes.TrimLeft(line, " \t")
	if len(t) == 0 || t[0] != '{' {
		return nil, false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(t, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// Next returns the next item, or io.EOF after the last one.
func (p *Parser) Next(policy BufferPolicy) (Item, error) {
	if !p.started {
		if _, err := p.Header(); err != nil {
			return Item{}, err
		}
	}
	var line []byte
	var eof bool
	for {
		var err error
		line, eof, err = p.readLine(p.lim.MaxItemHeader)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				return Item{}, frameErr(detailItemHeaderTooBig)
			}
			return Item{}, err
		}
		if len(bytes.TrimSpace(line)) > 0 {
			break
		}
		if eof {
			return Item{}, io.EOF
		}
	}
	p.items++
	if p.items > p.lim.MaxItems {
		return Item{}, &FrameError{Status: 413, Detail: detailTooManyItems}
	}
	h, err := parseItemHeader(line)
	if err != nil {
		return Item{}, err
	}
	max := int64(-1)
	if policy != nil {
		max = policy(h)
	}
	it := Item{Header: h, Kept: max >= 0}
	if h.HasLength {
		if eof && h.Length > 0 {
			return Item{}, frameErr(detailLengthBeyondEnd)
		}
		if err := p.readFixed(&it, max); err != nil {
			return Item{}, err
		}
		return it, nil
	}
	if eof {
		// Header was the last line: empty payload.
		if it.Kept {
			it.Payload = []byte{}
		}
		return it, nil
	}
	if err := p.readToNewline(&it, max); err != nil {
		return Item{}, err
	}
	return it, nil
}

func parseItemHeader(line []byte) (ItemHeader, error) {
	raw, ok := parseObject(line)
	if !ok {
		return ItemHeader{}, frameErr(detailInvalidItemHeader)
	}
	h := ItemHeader{Raw: raw, Length: -1}
	t, ok := raw["type"]
	if !ok {
		return ItemHeader{}, frameErr(detailInvalidItemHeader)
	}
	if err := json.Unmarshal(t, &h.Type); err != nil || bytes.Equal(bytes.TrimSpace(t), []byte("null")) {
		return ItemHeader{}, frameErr(detailInvalidItemHeader)
	}
	if l, ok := raw["length"]; ok {
		l = bytes.TrimSpace(l)
		if !bytes.Equal(l, []byte("null")) {
			n, err := strconv.ParseInt(string(l), 10, 64)
			if err != nil || n < 0 {
				return ItemHeader{}, frameErr(detailInvalidLength)
			}
			h.Length, h.HasLength = n, true
		}
	}
	return h, nil
}

// readFixed reads exactly Length payload bytes, then one optional '\n'.
func (p *Parser) readFixed(it *Item, max int64) error {
	n := it.Header.Length
	it.Size = n
	if it.Kept && n <= max {
		buf := make([]byte, n)
		if _, err := io.ReadFull(p.r, buf); err != nil {
			return p.shortRead(err)
		}
		it.Payload = buf
	} else {
		it.TooLarge = it.Kept
		got, err := io.CopyN(io.Discard, p.r, n)
		if got < n {
			if err == nil {
				err = io.EOF
			}
			return p.shortRead(err)
		}
	}
	if b, err := p.r.Peek(1); err == nil && b[0] == '\n' {
		_, _ = p.r.ReadByte()
	} else if err != nil && err != io.EOF {
		return &ReadError{err}
	}
	return nil
}

func (p *Parser) shortRead(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return frameErr(detailLengthBeyondEnd)
	}
	return &ReadError{err}
}

// readToNewline reads a payload that runs to the next '\n' or the end of the body.
func (p *Parser) readToNewline(it *Item, max int64) error {
	var buf []byte
	var size int64
	for {
		chunk, err := p.r.ReadSlice('\n')
		data := chunk
		done := false
		if err == nil {
			data = chunk[:len(chunk)-1]
			done = true
		} else if err == io.EOF {
			done = true
		} else if !errors.Is(err, bufio.ErrBufferFull) {
			return &ReadError{err}
		}
		size += int64(len(data))
		if it.Kept && !it.TooLarge {
			if size > max {
				it.TooLarge = true
				buf = nil
			} else {
				buf = append(buf, data...)
			}
		}
		if done {
			break
		}
	}
	it.Size = size
	if it.Kept && !it.TooLarge {
		if buf == nil {
			buf = []byte{}
		}
		it.Payload = buf
	}
	return nil
}
