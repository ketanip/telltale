package monitors

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// Public paths (no authentication; the unguessable token in the path is the credential).
const (
	HeartbeatPath = "/api/v1/heartbeat/{token}"
	BadgePath     = "/api/v1/badge/{file}" // {token}.svg
)

// Mount registers the heartbeat and badge handlers on mux under prefix ("" for the root). wire.go adds it
// to the server's routes.
func Mount(mux *http.ServeMux, s *Service, prefix string) {
	p := strings.TrimRight(prefix, "/")
	hb := s.HeartbeatHandler()
	mux.Handle("GET "+p+HeartbeatPath, hb)
	mux.Handle("POST "+p+HeartbeatPath, hb)
	mux.Handle("GET "+p+BadgePath, s.BadgeHandler())
}

// --- heartbeat ---------------------------------------------------------------------------------------

type pingWindow struct {
	start time.Time
	n     int
}

// allowPing is a fixed one-minute window per token (heartbeat_per_minute).
func (s *Service) allowPing(token string, now time.Time) (bool, time.Duration) {
	s.pingMu.Lock()
	defer s.pingMu.Unlock()
	if len(s.pings) > 10_000 {
		for k, w := range s.pings {
			if now.Sub(w.start) >= time.Minute {
				delete(s.pings, k)
			}
		}
	}
	w := s.pings[token]
	if w == nil || now.Sub(w.start) >= time.Minute {
		w = &pingWindow{start: now}
		s.pings[token] = w
	}
	if w.n >= s.opts.HeartbeatPerMinute {
		return false, time.Minute - now.Sub(w.start)
	}
	w.n++
	return true, 0
}

// HeartbeatHandler answers GET|POST /api/v1/heartbeat/{token}[?status=ok|error|in_progress]: one ping is
// one check-in of the heartbeat monitor (default ok). 200 "OK", 404 for an unknown token, 409 for a
// paused or disabled monitor, 429 above heartbeat_per_minute.
func (s *Service) HeartbeatHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token := r.PathValue("token")
		status := r.URL.Query().Get("status")
		if status == "" {
			status = CheckInOK
		}
		if status != CheckInOK && status != CheckInError && status != CheckInProgress {
			http.Error(w, "status must be ok, error or in_progress", http.StatusBadRequest)
			return
		}
		if len(token) != 26 {
			http.NotFound(w, r)
			return
		}
		if ok, retry := s.allowPing(token, s.clock.Now()); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(max(int(retry.Seconds()), 1)))
			http.Error(w, "too many pings", http.StatusTooManyRequests)
			return
		}
		switch err := s.Ping(r.Context(), token, status); {
		case err == nil:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("OK\n"))
		case errors.Is(err, ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, errInactive):
			http.Error(w, "monitor is paused or disabled", http.StatusConflict)
		default:
			s.log.Error("heartbeat not recorded", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})
}

var errInactive = fmt.Errorf("%w: monitor is paused or disabled", ErrConflict)

// Ping records one heartbeat ping (status ok, error or in_progress) for the monitor with this ping token.
func (s *Service) Ping(ctx context.Context, token, status string) error {
	var evs []eventbus.Event
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		evs = evs[:0]
		now := s.clock.Now()
		m, err := getMonitor(ctx, tx, "ping_token = ?", token)
		if err != nil {
			return err
		}
		if !m.Active() {
			return errInactive
		}
		ms := now.UnixMilli()
		var fin any
		if status != CheckInProgress {
			fin = ms
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO check_ins (monitor_id, status, expected_at, started_at, finished_at,
			created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			m.ID, status, ptrMs(m.NextExpectedAt), ms, fin, ms, ms).Scan(&id); err != nil {
			return err
		}
		prev := m.Status
		m.LastCheckInAt, m.LastCheckInStatus = &now, status
		advance(m, now)
		var ev eventbus.Event
		if status != CheckInProgress {
			reason := ""
			if status == CheckInError {
				reason = "heartbeat reported error"
			}
			ev = outcome(m, status, now, reason, id, time.Time{})
		}
		if err := saveState(ctx, tx, m, now); err != nil {
			return err
		}
		if err := recordStatusChange(ctx, tx, now, ActorHeartbeat, m, prev, ""); err != nil {
			return err
		}
		if ev != nil {
			evs = append(evs, ev)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.publish(ctx, evs)
	return nil
}

// --- badge -------------------------------------------------------------------------------------------

// BadgeHandler answers GET /api/v1/badge/{token}.svg with an SVG status badge: the monitor's name and
// up / down / missed / timeout / paused / disabled. Unknown tokens get 404 (no badge, so a guess learns
// nothing). Cached for 60 seconds.
func (s *Service) BadgeHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutSuffix(r.PathValue("file"), ".svg")
		if !ok || len(token) != 26 {
			http.NotFound(w, r)
			return
		}
		m, err := getMonitor(r.Context(), s.db.Read(), "badge_token = ?", token)
		if err == ErrNotFound {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.log.Error("badge lookup failed", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		label := r.URL.Query().Get("label")
		if label == "" {
			label = m.Name
		}
		value, color := badgeValue(m)
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		_, _ = w.Write([]byte(BadgeSVG(label, value, color)))
	})
}

func badgeValue(m *Monitor) (string, string) {
	switch m.Status {
	case StatusOK:
		if m.LastCheckInAt == nil {
			return "waiting", "#9f9f9f"
		}
		return "up", "#2e9e44"
	case StatusError:
		return "down", "#d73a3a"
	case StatusMissed:
		return "missed", "#d73a3a"
	case StatusTimeout:
		return "timeout", "#e5832b"
	case StatusPaused:
		return "paused", "#9f9f9f"
	default:
		return "disabled", "#9f9f9f"
	}
}

// BadgeSVG renders a flat two-part badge. Text is escaped; label is cut to 40 characters.
func BadgeSVG(label, value, color string) string {
	if utf8.RuneCountInString(label) > 40 {
		label = string([]rune(label)[:39]) + "…"
	}
	lw := textWidth(label) + 12
	vw := textWidth(value) + 12
	total := lw + vw
	l, v := html.EscapeString(label), html.EscapeString(value)
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="20" role="img" aria-label="%s: %s">`+
		`<title>%s: %s</title>`+
		`<linearGradient id="s" x2="0" y2="100%%"><stop offset="0" stop-color="#bbb" stop-opacity=".1"/><stop offset="1" stop-opacity=".1"/></linearGradient>`+
		`<clipPath id="r"><rect width="%d" height="20" rx="3" fill="#fff"/></clipPath>`+
		`<g clip-path="url(#r)"><rect width="%d" height="20" fill="#555"/><rect x="%d" width="%d" height="20" fill="%s"/>`+
		`<rect width="%d" height="20" fill="url(#s)"/></g>`+
		`<g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" font-size="11">`+
		`<text x="%d" y="14">%s</text><text x="%d" y="14">%s</text></g></svg>`,
		total, l, v, l, v, total, lw, lw, vw, color, total, lw/2, l, lw+vw/2, v)
}

// textWidth approximates Verdana 11px: about 7 px per character.
func textWidth(s string) int { return 7 * utf8.RuneCountInString(s) }
