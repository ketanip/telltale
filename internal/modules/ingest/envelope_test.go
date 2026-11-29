package ingest

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keepHandled buffers handled item types up to max bytes.
func keepHandled(max int64) BufferPolicy {
	return func(h ItemHeader) int64 {
		if isHandled(h.Type) {
			return max
		}
		return -1
	}
}

type parsed struct {
	types    []string
	payloads []string
	tooLarge []bool
}

func parseAll(body []byte, lim ParseLimits, policy BufferPolicy) (parsed, error) {
	p := NewParser(bytes.NewReader(body), lim)
	var out parsed
	if _, err := p.Header(); err != nil {
		return out, err
	}
	for {
		it, err := p.Next(policy)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out.types = append(out.types, it.Header.Type)
		out.payloads = append(out.payloads, string(it.Payload))
		out.tooLarge = append(out.tooLarge, it.TooLarge)
	}
}

func TestParseFraming(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		types    []string
		payloads []string
		status   int // 0 = ok
		detail   string
	}{
		{name: "python style with length and trailing newline",
			body:  "{\"event_id\":\"9ec79c33ec9942ab8353589fcb2e04dc\"}\n{\"type\":\"event\",\"length\":7}\n{\"a\":1}\n",
			types: []string{"event"}, payloads: []string{`{"a":1}`}},
		{name: "js style without length or trailing newline",
			body:  "{}\n{\"type\":\"session\"}\n{\"sid\":\"x\"}",
			types: []string{"session"}, payloads: []string{`{"sid":"x"}`}},
		{name: "mixed: json without length then attachment with length containing newlines",
			body:  "{}\n{\"type\":\"event\"}\n{\"x\":2}\n{\"type\":\"attachment\",\"length\":5}\na\nb\nc\n",
			types: []string{"event", "attachment"}, payloads: []string{`{"x":2}`, ""}},
		{name: "length counts bytes not characters",
			body:  "{}\n{\"type\":\"event\",\"length\":11}\n{\"é\":\"é\"}\n",
			types: []string{"event"}, payloads: []string{`{"é":"é"}`}},
		{name: "length payload may contain newline",
			body:  "{}\n{\"type\":\"check_in\",\"length\":6}\n{\n\"a\"}",
			types: []string{"check_in"}, payloads: []string{"{\n\"a\"}"}},
		{name: "crlf header lines are lenient",
			body:  "{}\r\n{\"type\":\"event\"}\r\n{}\r\n",
			types: []string{"event"}, payloads: []string{"{}\r"}},
		{name: "blank lines skipped", body: "{}\n\n\n{\"type\":\"event\",\"length\":2}\n{}\n\n  \n",
			types: []string{"event"}, payloads: []string{"{}"}},
		{name: "header only", body: "{}\n", types: nil},
		{name: "header only, no newline", body: "{}", types: nil},
		{name: "length zero", body: "{}\n{\"type\":\"event\",\"length\":0}\n",
			types: []string{"event"}, payloads: []string{""}},
		{name: "header as last line, no payload", body: "{}\n{\"type\":\"event\"}",
			types: []string{"event"}, payloads: []string{""}},
		{name: "unknown fields ignored", body: "{\"zzz\":[1]}\n{\"type\":\"replay_video\",\"foo\":{},\"length\":3}\nabc",
			types: []string{"replay_video"}, payloads: []string{""}},
		{name: "length null treated as absent", body: "{}\n{\"type\":\"event\",\"length\":null}\n{}\n",
			types: []string{"event"}, payloads: []string{"{}"}},

		{name: "empty body", body: "", status: 400, detail: detailEmptyEnvelope},
		{name: "header not json", body: "nope\n", status: 400, detail: detailInvalidHeader},
		{name: "header not object", body: "[1]\n", status: 400, detail: detailInvalidHeader},
		{name: "header null", body: "null\n", status: 400, detail: detailInvalidHeader},
		{name: "header trailing garbage", body: "{} x\n", status: 400, detail: detailInvalidHeader},
		{name: "item header not json", body: "{}\n{type}\n", status: 400, detail: detailInvalidItemHeader},
		{name: "item type missing", body: "{}\n{\"length\":1}\nx", status: 400, detail: detailInvalidItemHeader},
		{name: "item type not string", body: "{}\n{\"type\":1}\n{}", status: 400, detail: detailInvalidItemHeader},
		{name: "item type null", body: "{}\n{\"type\":null}\n{}", status: 400, detail: detailInvalidItemHeader},
		{name: "negative length", body: "{}\n{\"type\":\"event\",\"length\":-1}\n", status: 400, detail: detailInvalidLength},
		{name: "float length", body: "{}\n{\"type\":\"event\",\"length\":1.5}\nx", status: 400, detail: detailInvalidLength},
		{name: "string length", body: "{}\n{\"type\":\"event\",\"length\":\"2\"}\n{}", status: 400, detail: detailInvalidLength},
		{name: "length beyond end", body: "{}\n{\"type\":\"event\",\"length\":100}\n{}", status: 400, detail: detailLengthBeyondEnd},
		{name: "length beyond end of dropped item", body: "{}\n{\"type\":\"attachment\",\"length\":100}\nab", status: 400, detail: detailLengthBeyondEnd},
		{name: "length beyond end, header last", body: "{}\n{\"type\":\"event\",\"length\":3}", status: 400, detail: detailLengthBeyondEnd},
		{name: "framing error after a valid item", body: "{}\n{\"type\":\"event\"}\n{}\n{bad}\n", status: 400, detail: detailInvalidItemHeader},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseAll([]byte(tc.body), DefaultParseLimits(), keepHandled(1<<20))
			if tc.status != 0 {
				var fe *FrameError
				if !errors.As(err, &fe) || fe.Status != tc.status || fe.Detail != tc.detail {
					t.Fatalf("err = %v, want %d %q", err, tc.status, tc.detail)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if strings.Join(got.types, ",") != strings.Join(tc.types, ",") {
				t.Fatalf("types %v, want %v", got.types, tc.types)
			}
			for i, want := range tc.payloads {
				if got.payloads[i] != want {
					t.Errorf("payload %d = %q, want %q", i, got.payloads[i], want)
				}
			}
		})
	}
}

func TestParseLimits(t *testing.T) {
	lim := ParseLimits{MaxHeader: 32, MaxItemHeader: 24, MaxItems: 2}
	big := "{\"k\":\"" + strings.Repeat("x", 40) + "\"}\n"
	if _, err := parseAll([]byte(big), lim, nil); !isFrame(err, 400, detailHeaderTooLarge) {
		t.Fatalf("big header: %v", err)
	}
	bigItem := "{}\n{\"type\":\"event\",\"pad\":\"" + strings.Repeat("x", 30) + "\"}\n{}\n"
	if _, err := parseAll([]byte(bigItem), lim, nil); !isFrame(err, 400, detailItemHeaderTooBig) {
		t.Fatalf("big item header: %v", err)
	}
	three := "{}\n{\"type\":\"a\"}\nx\n{\"type\":\"b\"}\nx\n{\"type\":\"c\"}\nx\n"
	if _, err := parseAll([]byte(three), lim, nil); !isFrame(err, 413, detailTooManyItems) {
		t.Fatalf("too many items: %v", err)
	}
	// Exactly at the limits is fine.
	ok := "{\"k\":\"" + strings.Repeat("x", 24) + "\"}\n{\"type\":\"a\"}\nx\n{\"type\":\"b\"}\nx\n"
	if _, err := parseAll([]byte(ok), lim, nil); err != nil {
		t.Fatalf("at limits: %v", err)
	}
}

func isFrame(err error, status int, detail string) bool {
	var fe *FrameError
	return errors.As(err, &fe) && fe.Status == status && fe.Detail == detail
}

func TestParseItemSizeLimits(t *testing.T) {
	body := "{}\n{\"type\":\"event\",\"length\":10}\n0123456789\n{\"type\":\"session\"}\n" + strings.Repeat("y", 50) + "\n{\"type\":\"check_in\"}\n{}\n"
	got, err := parseAll([]byte(body), DefaultParseLimits(), keepHandled(8))
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, true, false}
	for i, w := range want {
		if got.tooLarge[i] != w {
			t.Errorf("item %d tooLarge=%v, want %v", i, got.tooLarge[i], w)
		}
	}
	if got.payloads[0] != "" || got.payloads[1] != "" || got.payloads[2] != "{}" {
		t.Errorf("payloads %q", got.payloads)
	}
}

// TestParseFixtures parses every captured body (decoded) and checks item types are found.
func TestParseFixtures(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(fixturesDir, "*", "*", "body*.bin"))
	if len(files) == 0 {
		t.Skip("no fixtures")
	}
	parsedN := 0
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		if len(raw) == 0 {
			continue // preflight
		}
		if raw[0] == 0x1f {
			zr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			raw, _ = io.ReadAll(zr)
		} else if raw[0] != '{' {
			continue // brotli
		}
		got, err := parseAll(raw, DefaultParseLimits(), keepHandled(1<<20))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if len(got.types) == 0 {
			t.Fatalf("%s: no items", f)
		}
		parsedN++
	}
	if parsedN < 40 {
		t.Fatalf("only %d fixture bodies parsed", parsedN)
	}
}

func FuzzParseEnvelope(f *testing.F) {
	seeds := []string{
		"{}\n{\"type\":\"event\",\"length\":2}\n{}\n",
		"{}\n{\"type\":\"session\"}\n{\"sid\":\"x\"}",
		"{\"event_id\":\"9ec79c33ec9942ab8353589fcb2e04dc\"}\n{\"type\":\"attachment\",\"length\":3}\na\nb",
		"{}\r\n\r\n{\"type\":\"check_in\"}\r\n{}",
		"",
		"{",
	}
	files, _ := filepath.Glob(filepath.Join(fixturesDir, "*", "*", "body*.bin"))
	for i, fpath := range files {
		if i%4 != 0 {
			continue
		}
		raw, _ := os.ReadFile(fpath)
		if len(raw) > 0 && raw[0] == '{' && len(raw) < 64<<10 {
			seeds = append(seeds, string(raw))
		}
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	lim := ParseLimits{MaxHeader: 4 << 10, MaxItemHeader: 1 << 10, MaxItems: 50}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := NewParser(bytes.NewReader(data), lim)
		if _, err := p.Header(); err != nil {
			var fe *FrameError
			if !errors.As(err, &fe) {
				t.Fatalf("header: non-frame error %v", err)
			}
			return
		}
		var total int64
		for n := 0; ; n++ {
			it, err := p.Next(keepHandled(256))
			if err == io.EOF {
				break
			}
			if err != nil {
				var fe *FrameError
				if !errors.As(err, &fe) {
					t.Fatalf("next: non-frame error %v", err)
				}
				return
			}
			if n >= lim.MaxItems {
				t.Fatalf("more than MaxItems items returned")
			}
			if int64(len(it.Payload)) > 256 {
				t.Fatalf("buffered %d bytes over the limit", len(it.Payload))
			}
			if it.Payload != nil && int64(len(it.Payload)) != it.Size {
				t.Fatalf("payload len %d != size %d", len(it.Payload), it.Size)
			}
			total += it.Size
			if total > int64(len(data)) {
				t.Fatalf("payload sizes %d exceed input %d", total, len(data))
			}
		}
	})
}
