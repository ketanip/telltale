package diskblob

import (
	"testing"

	"github.com/ketanip/telltale/internal/modules/sourcemaps"
	"github.com/ketanip/telltale/internal/modules/sourcemaps/blobtest"
)

func TestContract(t *testing.T) {
	blobtest.Run(t, func(t *testing.T) sourcemaps.BlobStore {
		s, err := sourcemaps.BlobStores.Open("disk", sourcemaps.BlobStoreConfig{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		return s
	})
}
