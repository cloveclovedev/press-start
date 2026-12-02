package alarm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mkuri/press-start/internal/core/calendar"
	"github.com/mkuri/press-start/internal/core/monitor"
	"github.com/mkuri/press-start/internal/core/settings"
)

// readFailed is the record and the kind of the failure of a calendar read.
const readFailed = "calendar read failed"

// hiddenID replaces a calendar ID in the detail of a failure.
const hiddenID = "[calendar ID]"

// Poller reads the calendar in its own goroutine and keeps the last events
// that it read. The Scheduler takes the events from the Poller, so the
// decision of the wake time never waits for the calendar.
type Poller struct {
	Clock    Clock
	Settings SettingsSource
	Source   calendar.Source
	// Reporter takes the failure of a calendar read. Nil means no reports.
	Reporter monitor.Reporter
	Logger   *slog.Logger
	// Location is the time zone of the wake time.
	Location *time.Location

	mu     sync.Mutex
	events []calendar.Event
}

// Events returns the events of the last successful read. It is nil before
// the first successful read.
func (p *Poller) Events() []calendar.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

// Run reads the calendar right away, then again after each read interval of
// the settings, until ctx ends. Each read asks for the events of today and
// tomorrow. A failed read keeps the last events, is recorded, and is reported
// as a failure that lasts until the next successful read. The
// interval runs from the start of one read to the start of the next, and a
// read that takes longer than the interval is stopped, so the reads keep
// their interval also when one is stuck. No failure starts a read earlier
// than that, also not an expired token, because a quick retry does not fix
// it. Run returns ctx.Err(), or an error right away when Location is missing.
func (p *Poller) Run(ctx context.Context) error {
	if p.Location == nil {
		return errors.New("alarm: the poller has no location")
	}
	for {
		c := p.Settings.Current().Calendar
		interval := c.ReadInterval
		if interval <= 0 {
			interval = settings.DefaultReadInterval
		}
		next := p.Clock.After(interval)
		p.read(ctx, c.Calendars, interval)
		// After a long read, next can be ready too, and select could take it.
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-next:
		}
	}
}

func (p *Poller) read(ctx context.Context, calendars []string, timeout time.Duration) {
	now := p.Clock.Now().In(p.Location)
	y, m, d := now.Date()
	from := time.Date(y, m, d, 0, 0, 0, 0, p.Location)
	to := time.Date(y, m, d+2, 0, 0, 0, 0, p.Location)

	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	events, err := p.Source.Events(readCtx, calendars, from, to)
	if err != nil {
		if ctx.Err() != nil {
			// The service stops, so the read did not fail.
			return
		}
		p.record(ctx, slog.LevelError, readFailed, "error", err, "token_expired", errors.Is(err, calendar.ErrTokenExpired))
		if p.Reporter != nil {
			// Every failed read reports, so that the detail follows the
			// latest cause.
			p.Reporter.Fail(readFailed, hideIDs(err.Error(), calendars))
		}
		return
	}
	p.mu.Lock()
	p.events = events
	p.mu.Unlock()
	if p.Reporter != nil {
		p.Reporter.Clear(readFailed)
	}
}

// hideIDs replaces each calendar ID of ids in text with hiddenID. A Source
// must not put an ID in an error, but the text leaves the home server, so a
// mistake of a Source must not leak one. Any character of the ID can be
// URL-escaped, also more than once, because a path and a query escape
// different characters.
func hideIDs(text string, ids []string) string {
	// The longest first, so that an ID that starts with another one is
	// replaced as a whole.
	ids = slices.SortedFunc(slices.Values(ids), func(a, b string) int { return len(b) - len(a) })
	var patterns []string
	for _, id := range ids {
		if id == "" {
			continue
		}
		var b strings.Builder
		for _, r := range id {
			b.WriteString("(?:" + regexp.QuoteMeta(string(r)) + "|")
			for _, c := range []byte(string(r)) {
				fmt.Fprintf(&b, "%%(?:25)*%02X", c)
			}
			if r == ' ' {
				// A query escapes a space as a plus sign.
				b.WriteString(`|\+|%(?:25)*2B`)
			}
			b.WriteString(")")
		}
		patterns = append(patterns, b.String())
	}
	if len(patterns) == 0 {
		return text
	}
	re, err := regexp.Compile("(?i)" + strings.Join(patterns, "|"))
	if err != nil {
		// The text can hold an ID, and a failure without a detail is still
		// a failure.
		return ""
	}
	return re.ReplaceAllLiteralString(text, hiddenID)
}

// record logs msg at the time of the Clock.
func (p *Poller) record(ctx context.Context, level slog.Level, msg string, args ...any) {
	record(ctx, p.Clock, p.Logger, level, msg, args...)
}
