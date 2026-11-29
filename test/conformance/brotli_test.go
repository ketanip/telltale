package conformance_test

import (
	"io"

	"github.com/andybalholm/brotli"

	"github.com/ketanip/telltale/test/conformance/runner"
)

// The runner reads envelope headers of brotli bodies itself (python/compression_br).
func init() {
	runner.BrotliReader = func(r io.Reader) io.Reader { return brotli.NewReader(r) }
}
