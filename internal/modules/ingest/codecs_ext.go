package ingest

// Brotli and zstd decoders (spec 6.1). They need two third-party modules that are not yet in go.mod, so
// this file only builds with `-tags telltale_extcodecs`. To enable for good:
//
//	go get github.com/andybalholm/brotli@v1.3.0 github.com/klauspost/compress@v1.20.5
//
// then delete the build constraint above.

import (
	"io"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func init() {
	RegisterDecoder("br", func(r io.Reader) (io.ReadCloser, error) {
		return io.NopCloser(brotli.NewReader(r)), nil
	})
	RegisterDecoder("zstd", func(r io.Reader) (io.ReadCloser, error) {
		d, err := zstd.NewReader(r,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(8<<20),
			zstd.WithDecoderMaxMemory(64<<20),
			zstd.WithDecoderLowmem(true),
		)
		if err != nil {
			return nil, err
		}
		return zstdCloser{d}, nil
	})
}

type zstdCloser struct{ *zstd.Decoder }

func (z zstdCloser) Close() error { z.Decoder.Close(); return nil }
