package config

import (
	"strings"
	"testing"
	"time"
)

func TestIngestDefaults(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := cfg.Ingest, DefaultIngest(); got != want {
		t.Fatalf("ingest = %+v, want %+v", got, want)
	}
}

func TestIngestParsesReadableValues(t *testing.T) {
	cfg, err := Parse([]byte(`url: http://localhost:7419
ingest:
  max_body_size: 10MiB
  max_envelope_size: 50 MiB
  max_items: 500
  max_event_size: 2MB
  max_check_in_size: 65536
  max_session_size: 64KiB
  max_in_flight: 32
  backpressure_retry_after: 10s
  default_daily_cap: 5000
  queue_size: 2000
  batch_size: 200
  flush_interval: 100ms
  processors: 2
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := Ingest{
		MaxBodySize: 10 * MiB, MaxEnvelopeSize: 50 * MiB, MaxItems: 500, MaxEventSize: 2_000_000,
		MaxCheckInSize: 64 * KiB, MaxSessionSize: 64 * KiB, MaxInFlight: 32,
		BackpressureRetryAfter: 10 * time.Second, DefaultDailyCap: 5000, QueueSize: 2000,
		BatchSize: 200, FlushInterval: 100 * time.Millisecond, Processors: 2,
	}
	if cfg.Ingest != want {
		t.Fatalf("ingest = %+v\nwant     %+v", cfg.Ingest, want)
	}
}

func TestIngestValidationReportsAll(t *testing.T) {
	_, err := Parse([]byte(`url: http://localhost:7419
ingest:
  max_body_size: 10B
  max_event_size: 200MiB
  max_items: -1
  max_in_flight: 100000
  backpressure_retry_after: 500ms
  default_daily_cap: -3
  flush_interval: 1s
  processors: 1000
`))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, w := range []string{
		"ingest.max_body_size 10B", "ingest.max_event_size 200MiB", "must not exceed ingest.max_envelope_size",
		"ingest.max_items -1", "ingest.max_in_flight 100000", "ingest.backpressure_retry_after 500ms",
		"ingest.default_daily_cap -3", "ingest.flush_interval 1s", "(D28)", "ingest.processors 1000",
	} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error missing %q:\n%v", w, err)
		}
	}
}

func TestIngestRejectsBadSizes(t *testing.T) {
	for _, v := range []string{"20 MiBs", "lots", "-5", "1.5MiB", "[1]"} {
		_, err := Parse([]byte("url: http://localhost:7419\ningest:\n  max_body_size: " + v + "\n"))
		if err == nil {
			t.Errorf("%q: expected an error", v)
		}
	}
}

func TestByteSizeString(t *testing.T) {
	for in, want := range map[ByteSize]string{20 * MiB: "20MiB", 100 * KiB: "100KiB", 2 * GiB: "2GiB", 1500: "1500B", 0: "0B"} {
		if got := in.String(); got != want {
			t.Errorf("%d: %q, want %q", int64(in), got, want)
		}
	}
}
