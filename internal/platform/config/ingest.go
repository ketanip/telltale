package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Ingest holds the `ingest:` section (ingest spec section 11, D28). Every key is optional; DefaultIngest
// holds the defaults. wire.go maps it onto ingest.Options, the errortracker queue and the batch writer.
type Ingest struct {
	MaxBodySize     ByteSize `yaml:"max_body_size"`     // compressed request body
	MaxEnvelopeSize ByteSize `yaml:"max_envelope_size"` // decompressed envelope
	MaxItems        int      `yaml:"max_items"`         // items per envelope
	MaxEventSize    ByteSize `yaml:"max_event_size"`    // one event payload
	MaxCheckInSize  ByteSize `yaml:"max_check_in_size"` // one check_in payload
	MaxSessionSize  ByteSize `yaml:"max_session_size"`  // one session / sessions payload
	MaxInFlight     int      `yaml:"max_in_flight"`     // concurrent ingest requests

	// BackpressureRetryAfter is the Retry-After sent when the queue is full or max_in_flight is reached.
	BackpressureRetryAfter time.Duration `yaml:"backpressure_retry_after"`
	// DefaultDailyCap is the daily error cap of a project that sets none; 0 means no cap.
	DefaultDailyCap int64 `yaml:"default_daily_cap"`
	// QueueSize is the capacity of the in-memory ingest queue, in work units (spec section 10).
	QueueSize int `yaml:"queue_size"`

	// Batch writer tuning (D28). Zero means the writer's default.
	BatchSize     int           `yaml:"batch_size"`     // work units per write transaction (default 2000)
	FlushInterval time.Duration `yaml:"flush_interval"` // longest wait in a partial batch (default and max 250ms)
	Processors    int           `yaml:"processors"`     // grouping goroutines (default min(4, CPUs))
}

// MaxFlushInterval is the D28 ceiling for ingest.flush_interval.
const MaxFlushInterval = 250 * time.Millisecond

// DefaultIngest returns the spec defaults (sections 6.2, 8.4, 10 and 11).
func DefaultIngest() Ingest {
	return Ingest{
		MaxBodySize:            20 * MiB,
		MaxEnvelopeSize:        100 * MiB,
		MaxItems:               1000,
		MaxEventSize:           1 * MiB,
		MaxCheckInSize:         100 * KiB,
		MaxSessionSize:         100 * KiB,
		MaxInFlight:            256,
		BackpressureRetryAfter: 5 * time.Second,
		QueueSize:              10000,
	}
}

// applyDefaults fills the keys left out (or written as 0). default_daily_cap is not touched: its 0 means
// "no cap", which is also the default. batch_size, flush_interval and processors keep 0 = writer default.
func (i *Ingest) applyDefaults() {
	d := DefaultIngest()
	if i.MaxBodySize == 0 {
		i.MaxBodySize = d.MaxBodySize
	}
	if i.MaxEnvelopeSize == 0 {
		i.MaxEnvelopeSize = d.MaxEnvelopeSize
	}
	if i.MaxItems == 0 {
		i.MaxItems = d.MaxItems
	}
	if i.MaxEventSize == 0 {
		i.MaxEventSize = d.MaxEventSize
	}
	if i.MaxCheckInSize == 0 {
		i.MaxCheckInSize = d.MaxCheckInSize
	}
	if i.MaxSessionSize == 0 {
		i.MaxSessionSize = d.MaxSessionSize
	}
	if i.MaxInFlight == 0 {
		i.MaxInFlight = d.MaxInFlight
	}
	if i.BackpressureRetryAfter == 0 {
		i.BackpressureRetryAfter = d.BackpressureRetryAfter
	}
	if i.QueueSize == 0 {
		i.QueueSize = d.QueueSize
	}
}

func (i *Ingest) validate() []error {
	var errs []error
	size := func(key string, v, lo, hi ByteSize) {
		if v < lo || v > hi {
			errs = append(errs, fmt.Errorf("ingest.%s %s must be between %s and %s", key, v, lo, hi))
		}
	}
	intIn := func(key string, v, lo, hi int64) {
		if v < lo || v > hi {
			errs = append(errs, fmt.Errorf("ingest.%s %d must be between %d and %d", key, v, lo, hi))
		}
	}
	size("max_body_size", i.MaxBodySize, 1*KiB, 1*GiB)
	size("max_envelope_size", i.MaxEnvelopeSize, 1*KiB, 4*GiB)
	size("max_event_size", i.MaxEventSize, 1*KiB, 100*MiB)
	size("max_check_in_size", i.MaxCheckInSize, 1*KiB, 10*MiB)
	size("max_session_size", i.MaxSessionSize, 1*KiB, 10*MiB)
	if i.MaxEventSize > i.MaxEnvelopeSize {
		errs = append(errs, fmt.Errorf("ingest.max_event_size %s must not exceed ingest.max_envelope_size %s", i.MaxEventSize, i.MaxEnvelopeSize))
	}
	intIn("max_items", int64(i.MaxItems), 1, 100_000)
	intIn("max_in_flight", int64(i.MaxInFlight), 1, 65_536)
	intIn("queue_size", int64(i.QueueSize), 1, 10_000_000)
	if i.DefaultDailyCap < 0 {
		errs = append(errs, fmt.Errorf("ingest.default_daily_cap %d must be 0 (no cap) or more", i.DefaultDailyCap))
	}
	if r := i.BackpressureRetryAfter; r < time.Second || r > time.Hour {
		errs = append(errs, fmt.Errorf("ingest.backpressure_retry_after %s must be between 1s and 1h", r))
	}
	if i.BatchSize != 0 {
		intIn("batch_size", int64(i.BatchSize), 1, 100_000)
	}
	if i.BatchSize > i.QueueSize && i.QueueSize > 0 {
		errs = append(errs, fmt.Errorf("ingest.batch_size %d must not exceed ingest.queue_size %d", i.BatchSize, i.QueueSize))
	}
	if f := i.FlushInterval; f != 0 && (f < time.Millisecond || f > MaxFlushInterval) {
		errs = append(errs, fmt.Errorf("ingest.flush_interval %s must be between 1ms and %s (D28)", f, MaxFlushInterval))
	}
	if i.Processors != 0 {
		intIn("processors", int64(i.Processors), 1, 256)
	}
	return errs
}

// ByteSize is a size in bytes, written in telltale.yml as a plain number of bytes or a number with a unit:
// B, KiB, MiB, GiB (powers of 1024) or KB, MB, GB (powers of 1000), e.g. "20MiB", "100KiB", "1048576".
type ByteSize int64

// Byte-size units.
const (
	KiB ByteSize = 1 << 10
	MiB ByteSize = 1 << 20
	GiB ByteSize = 1 << 30
)

var byteUnits = []struct {
	suffix string
	mult   ByteSize
}{ // longest suffixes first, so "MiB" is not read as "B"
	{"kib", KiB}, {"mib", MiB}, {"gib", GiB},
	{"kb", 1000}, {"mb", 1000 * 1000}, {"gb", 1000 * 1000 * 1000},
	{"b", 1},
}

// ParseByteSize reads "20MiB", "100 KiB", "1MB" or "1024" (bytes).
func ParseByteSize(s string) (ByteSize, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	mult := ByteSize(1)
	for _, u := range byteUnits {
		if strings.HasSuffix(t, u.suffix) {
			t, mult = strings.TrimSpace(strings.TrimSuffix(t, u.suffix)), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q: write a whole number of bytes or use a unit, e.g. 20MiB, 100KiB", s)
	}
	if n > int64(1<<62)/int64(mult) {
		return 0, fmt.Errorf("size %q is too large", s)
	}
	return ByteSize(n) * mult, nil
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (b *ByteSize) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: a size must be a value such as 20MiB", n.Line)
	}
	v, err := ParseByteSize(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*b = v
	return nil
}

// String prints the size with the largest binary unit that divides it exactly ("20MiB", "1500B").
func (b ByteSize) String() string {
	switch {
	case b != 0 && b%GiB == 0:
		return strconv.FormatInt(int64(b/GiB), 10) + "GiB"
	case b != 0 && b%MiB == 0:
		return strconv.FormatInt(int64(b/MiB), 10) + "MiB"
	case b != 0 && b%KiB == 0:
		return strconv.FormatInt(int64(b/KiB), 10) + "KiB"
	}
	return strconv.FormatInt(int64(b), 10) + "B"
}
