package errortracker

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"runtime"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

// PreparedEvent is one event ready for the Store: grouped, its ids decoded, its payload compressed.
// Processors build it in parallel; the single writer only writes it.
type PreparedEvent struct {
	ProjectID   int64
	KeyID       int64
	EventID     [16]byte
	EventIDHex  string
	ReceivedAt  int64 // Unix ms
	OccurredAt  int64 // Unix ms (event timestamp after drift correction)
	Level       string
	Platform    string
	Release     string // "" = none
	Environment string // "" = none
	HasUser     bool
	UserHash    int64 // schema spec 5.3
	Handled     bool
	Group       Grouping
	Tags        []Tag // sorted by key; the derived "user" tag is never included
	PayloadSize int   // uncompressed bytes
	Payload     []byte
}

// Tag is one tag of an event.
type Tag struct{ Key, Value string }

// PayloadFormatZstd is events.payload_format 1: zstd-compressed JSON, no dictionary.
const PayloadFormatZstd = 1

// zstd level 3 (SpeedDefault) per schema spec 5.4. EncodeAll is safe for concurrent use and runs up to
// the encoder's concurrency at once: with 1 the writer's processors queued on a single encoder (P2), so it
// is one per CPU. The output does not depend on it (same level, no dictionary: payload format 1).
var payloadEncoder, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault),
	zstd.WithEncoderConcurrency(runtime.GOMAXPROCS(0)))

// payloadDecoder is used by readers (and tests) to decompress a payload.
var payloadDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(0))

// DecodePayload decompresses an events.payload of format 1.
func DecodePayload(b []byte) ([]byte, error) { return payloadDecoder.DecodeAll(b, nil) }

var validLevels = map[string]bool{"fatal": true, "error": true, "warning": true, "info": true, "debug": true}

// Prepare groups an event and builds its PreparedEvent (no symbolication: grouping version 1 hashes).
func Prepare(u *ingest.EventItem) (*PreparedEvent, error) { return prepare(u, false) }

// PrepareSymbolicated is Prepare for an event whose frames a Symbolicator changed (GroupingVersion).
func PrepareSymbolicated(u *ingest.EventItem) (*PreparedEvent, error) { return prepare(u, true) }

// prepare is Prepare; symbolicated says the Symbolicator changed the event's frames (GroupingVersion).
func prepare(u *ingest.EventItem, symbolicated bool) (*PreparedEvent, error) {
	r := &u.Record
	id, err := hex.DecodeString(r.EventID)
	if err != nil || len(id) != 16 {
		return nil, fmt.Errorf("event_id %q is not 32 hex digits", r.EventID)
	}
	p := &PreparedEvent{
		ProjectID:   u.ProjectID,
		KeyID:       u.KeyID,
		EventIDHex:  r.EventID,
		ReceivedAt:  ms(u.Received),
		Level:       r.Level,
		Platform:    r.Platform,
		Release:     r.Release,
		Environment: r.Environment,
		Handled:     r.Handled,
		PayloadSize: len(u.Payload),
	}
	copy(p.EventID[:], id)
	if p.ReceivedAt == 0 {
		p.ReceivedAt = ms(r.Received)
	}
	p.OccurredAt = ms(r.Timestamp)
	if r.Timestamp.IsZero() {
		p.OccurredAt = p.ReceivedAt
	}
	if !validLevels[p.Level] {
		p.Level = "error"
	}
	if p.Platform == "" {
		p.Platform = "other"
	}
	if key := UserKey(r); key != "" {
		p.HasUser, p.UserHash = true, UserHash(key)
	}
	if symbolicated {
		p.Group = groupVersion(r, u.Payload, GroupingVersion)
	} else {
		p.Group = groupVersion(r, u.Payload, GroupingVersionV1)
	}
	p.Tags = make([]Tag, 0, len(r.Tags))
	for k, v := range r.Tags {
		if k == "user" || k == "" {
			continue
		}
		p.Tags = append(p.Tags, Tag{truncateRunes(k, 200), truncateRunes(v, 200)})
	}
	sort.Slice(p.Tags, func(i, j int) bool { return p.Tags[i].Key < p.Tags[j].Key })
	p.Payload = payloadEncoder.EncodeAll(u.Payload, make([]byte, 0, len(u.Payload)/3+64))
	return p, nil
}

// UserKey is the affected-user key (ingest spec 7.1): first present of id, email, username, ip.
func UserKey(r *ingest.EventRecord) string {
	switch {
	case r.UserID != "":
		return "id:" + r.UserID
	case r.UserEmail != "":
		return "email:" + r.UserEmail
	case r.UserUsername != "":
		return "username:" + r.UserUsername
	case r.UserIPAddress != "":
		return "ip:" + r.UserIPAddress
	}
	return ""
}

// UserHash is the first 8 bytes of SHA-256 of the user key, big-endian, as a signed int64 (schema
// spec 5.3). Erasure hashes identifiers the same way.
func UserHash(key string) int64 {
	sum := sha256.Sum256([]byte(key))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
