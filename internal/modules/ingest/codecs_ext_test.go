package ingest

import (
	"bytes"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func TestExtCodecs(t *testing.T) {
	env := eventEnvelope()
	var br bytes.Buffer
	bw := brotli.NewWriter(&br)
	_, _ = bw.Write(env)
	_ = bw.Close()
	zw, _ := zstd.NewWriter(nil)
	zs := zw.EncodeAll(env, nil)
	for _, tc := range []struct {
		name, enc string
		body      []byte
	}{
		{"br", "br", br.Bytes()},
		{"zstd", "zstd", zs},
		{"zstd sniffed", "", zs},
		{"gzip then br", "gzip, br", func() []byte {
			var b bytes.Buffer
			w := brotli.NewWriter(&b)
			_, _ = w.Write(gz(env))
			_ = w.Close()
			return b.Bytes()
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			h := authHdr()
			if tc.enc != "" {
				h["Content-Encoding"] = tc.enc
			}
			if w := e.post("/api/1/envelope/", h, tc.body); w.Code != 200 {
				t.Fatalf("status %d %s", w.Code, w.Body.String())
			}
		})
	}
}
