package routes

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// window is the period a statistics request covers: [From, To). A request names it with from and to (RFC 3339, or a
// day as 2006-01-02, the to day included), or with days, or hours, counted back from now.
type window struct {
	From, To time.Time
	// Custom is true when the request gave from or to: the period does not end now.
	Custom bool
	Open   bool
}

var openEnd = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

func (w window) Until() time.Time {
	if w.Open {
		return openEnd
	}
	return w.To
}

// Days is the window's length in whole days, at least 1: the number of points of a daily series.
func (w window) Days() int {
	return max(1, int(math.Ceil(w.To.Sub(w.From).Hours()/24)))
}

func (w window) Hours() int {
	return max(1, int(math.Ceil(w.To.Sub(w.From).Hours())))
}

func parseInstant(raw string, endOfDay bool) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	if d, err := time.Parse("2006-01-02", raw); err == nil {
		if endOfDay {
			d = d.AddDate(0, 0, 1)
		}
		return d.UTC(), nil
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.UnixMilli(ms).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("%q is not a date: use RFC 3339 (2026-12-01T00:00:00Z), a day (2026-12-01) or Unix milliseconds", raw)
}

// parseWindow reads the request's period. maxDays bounds its length (0: no bound); defDays applies when the request
// names none.
func parseWindow(r *http.Request, defDays, maxDays int, now time.Time) (window, error) {
	q := r.URL.Query()
	now = now.UTC()
	w := window{To: now, Open: true}
	if raw := q.Get("to"); raw != "" {
		t, err := parseInstant(raw, true)
		if err != nil {
			return window{}, fmt.Errorf("to: %w", err)
		}
		w.To, w.Custom, w.Open = t, true, false
	}
	switch {
	case q.Get("from") != "":
		t, err := parseInstant(q.Get("from"), false)
		if err != nil {
			return window{}, fmt.Errorf("from: %w", err)
		}
		w.From, w.Custom = t, true
	case q.Get("hours") != "":
		n, err := strconv.Atoi(q.Get("hours"))
		if err != nil || n <= 0 {
			return window{}, fmt.Errorf("hours must be a positive whole number")
		}
		w.From = w.To.Add(-time.Duration(n) * time.Hour)
	case q.Get("days") != "":
		n, err := strconv.Atoi(q.Get("days"))
		if err != nil || n <= 0 || (maxDays > 0 && n > maxDays) {
			if maxDays > 0 {
				return window{}, fmt.Errorf("days must be between 1 and %d", maxDays)
			}
			return window{}, fmt.Errorf("days must be a positive whole number")
		}
		w.From = w.To.AddDate(0, 0, -n)
	default:
		w.From = w.To.AddDate(0, 0, -defDays)
	}
	if !w.From.Before(w.To) {
		return window{}, fmt.Errorf("from must be before to")
	}
	if maxDays > 0 && w.To.Sub(w.From) > time.Duration(maxDays)*24*time.Hour+time.Hour {
		return window{}, fmt.Errorf("the period is longer than %d days", maxDays)
	}
	return w, nil
}

// mustWindow is parseWindow answering 400 with the reason when the period is not valid.
func mustWindow(w http.ResponseWriter, r *http.Request, defDays, maxDays int) (window, bool) {
	win, err := parseWindow(r, defDays, maxDays, time.Now())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return window{}, false
	}
	return win, true
}
