package activityview

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Format is an export format.
type Format string

// Export formats.
const (
	FormatCSV  Format = "csv"
	FormatJSON Format = "json" // one JSON array, streamed
)

// ContentType is the HTTP Content-Type for f.
func (f Format) ContentType() string {
	if f == FormatCSV {
		return "text/csv; charset=utf-8"
	}
	return "application/json"
}

// CSVHeader is the CSV export's first row.
var CSVHeader = []string{"id", "created_at", "actor_type", "actor_id", "actor_name", "via", "trust_level",
	"action", "target_type", "target_id", "project_id", "details"}

// Export writes every entry matching f (same rules as List) to w, newest first, reading pages of 500 by
// keyset so memory stays flat. Exports are an action (D18): it first records activity.export by actor
// with the filter and format, in its own transaction. It returns how many entries it wrote.
func (s *Service) Export(ctx context.Context, actor activity.Actor, f Filter, format Format, w io.Writer) (int, error) {
	if format != FormatCSV && format != FormatJSON {
		return 0, fmt.Errorf("%w: format must be csv or json", ErrInvalid)
	}
	if err := f.validate(); err != nil {
		return 0, err
	}
	if err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return activity.Record(ctx, tx, s.clock.Now(), actor, activity.Entry{
			Action: "activity.export", TargetType: "activity_log", Details: map[string]any{
				"format": string(format), "filter": filterDetails(f)}})
	}); err != nil {
		return 0, fmt.Errorf("record export: %w", err)
	}

	bw := bufio.NewWriterSize(w, 64<<10)
	var cw *csv.Writer
	if format == FormatCSV {
		cw = csv.NewWriter(bw)
		if err := cw.Write(CSVHeader); err != nil {
			return 0, err
		}
	} else if _, err := bw.WriteString("["); err != nil {
		return 0, err
	}

	n := 0
	var cur *cursorKey
	for {
		p, err := s.page(ctx, f, exportPage, cur)
		if err != nil {
			return n, err
		}
		for _, e := range p.Entries {
			if cw != nil {
				err = cw.Write(csvRow(e))
			} else {
				if n > 0 {
					if err = bw.WriteByte(','); err != nil {
						return n, err
					}
				}
				var b []byte
				if b, err = json.Marshal(e); err == nil {
					_, err = bw.Write(b)
				}
			}
			if err != nil {
				return n, err
			}
			n++
		}
		if p.Next == "" {
			break
		}
		last := p.Entries[len(p.Entries)-1]
		cur = &cursorKey{at: last.CreatedAt.UnixMilli(), id: last.ID}
		if cw != nil {
			cw.Flush()
			if err := cw.Error(); err != nil {
				return n, err
			}
		}
	}
	if cw != nil {
		cw.Flush()
		if err := cw.Error(); err != nil {
			return n, err
		}
	} else if _, err := bw.WriteString("]\n"); err != nil {
		return n, err
	}
	return n, bw.Flush()
}

func csvRow(e Entry) []string {
	id := func(p *int64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatInt(*p, 10)
	}
	return []string{strconv.FormatInt(e.ID, 10), e.CreatedAt.Format(time.RFC3339Nano), e.ActorType, id(e.ActorID),
		safeCell(e.ActorName), e.Via, e.TrustLevel, e.Action, safeCell(e.TargetType), id(e.TargetID), id(e.ProjectID),
		safeCell(string(e.Details))}
}

// safeCell stops spreadsheet formula injection: a cell starting with = + - @ tab or CR gets a leading '.
func safeCell(s string) string {
	if s != "" {
		switch s[0] {
		case '=', '+', '-', '@', '\t', '\r':
			return "'" + s
		}
	}
	return s
}

func filterDetails(f Filter) map[string]any {
	d := map[string]any{}
	if f.ActorType != "" {
		d["actor_type"] = string(f.ActorType)
	}
	if f.ActorID != 0 {
		d["actor_id"] = f.ActorID
	}
	if f.Action != "" {
		d["action"] = f.Action
	}
	if f.ProjectID != 0 {
		d["project_id"] = f.ProjectID
	}
	if f.TargetType != "" {
		d["target_type"] = f.TargetType
	}
	if f.TargetID != 0 {
		d["target_id"] = f.TargetID
	}
	if !f.From.IsZero() {
		d["from"] = f.From.UTC().Format(time.RFC3339)
		d["to"] = f.To.UTC().Format(time.RFC3339)
	}
	return d
}
