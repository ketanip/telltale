package memquota

import (
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/ingest/quotatest"
)

func TestContract(t *testing.T) {
	quotatest.Run(t, func(c ingest.QuotaConfig) ingest.Quotas { return New(c) })
}

func TestRegistered(t *testing.T) {
	q, err := ingest.QuotaDrivers.Open("memory", ingest.DefaultQuotaConfig())
	if err != nil || q == nil {
		t.Fatalf("Open(memory) = %v, %v", q, err)
	}
}
