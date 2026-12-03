// Package monitor keeps the failures of press-start that last and notifies an
// external monitor of the current state.
//
// The monitor has one check for the whole of press-start. A regular success
// would clear a failure that still lasts, so every notification sends the
// current state: a failure that lists the lasting kinds with their details, or
// a success when no kind lasts.
package monitor

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mkuri/press-start/internal/core/settings"
)

// maxDetail is the longest detail of a failure in bytes.
const maxDetail = 500

// Notifier sends one notification to the external monitor.
type Notifier interface {
	Success(ctx context.Context) error
	Fail(ctx context.Context, body string) error
}

// Reporter takes the start and the end of a failure. Feature code reports
// through it, and a call never waits for the monitor.
//
// A kind is a fixed name, such as "calendar read failed". The detail of a
// failure leaves the home server, so it must not hold a secret value, the
// content of a calendar event, a personal identifier such as a calendar ID, or
// a file path of the host.
type Reporter interface {
	// Fail records that a failure of the kind lasts, and its reason in detail.
	// Only the first line of detail is kept, up to 500 bytes. With an empty
	// detail, the notification names only the kind. A kind that already lasts
	// gets the new detail, also when it is empty.
	Fail(kind, detail string)
	// Clear records that the failure of the kind ended.
	Clear(kind string)
}

// Clock tells the time and waits. Tests replace it so that they take no real
// time.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// SettingsSource gives the current settings. *settings.Store is one.
type SettingsSource interface {
	Current() settings.Settings
}

// Monitor keeps the lasting failures and sends the notifications from Run.
type Monitor struct {
	clock    Clock
	settings SettingsSource
	notifier Notifier
	logger   *slog.Logger

	// changed wakes Run when a change waits to be sent. It holds at most
	// one signal, so Fail and Clear never block.
	changed chan struct{}

	mu      sync.Mutex
	kinds   map[string]string // the detail of each lasting kind
	pending bool
}

var _ Reporter = (*Monitor)(nil)

// New returns a Monitor with no lasting failure.
func New(clock Clock, source SettingsSource, notifier Notifier, logger *slog.Logger) *Monitor {
	return &Monitor{
		clock:    clock,
		settings: source,
		notifier: notifier,
		logger:   logger,
		changed:  make(chan struct{}, 1),
		kinds:    map[string]string{},
	}
}

// Fail records that a failure of the kind lasts. A kind that starts asks Run
// to send a failure. A kind that already lasts gets the new detail, which goes
// out with the next notification. Fail only changes the state and returns at
// once.
func (m *Monitor) Fail(kind, detail string) {
	// A copy, so that the rest of a long text does not stay in memory.
	detail = strings.Clone(shorten(detail))
	m.mu.Lock()
	defer m.mu.Unlock()
	_, lasts := m.kinds[kind]
	m.kinds[kind] = detail
	if !lasts {
		m.markPending()
	}
}

// shorten returns the first line of detail, cut to at most maxDetail bytes. It
// does not cut inside a character. Invalid UTF-8, such as raw command output,
// becomes the replacement character.
func shorten(detail string) string {
	if i := strings.IndexAny(detail, "\r\n"); i >= 0 {
		detail = detail[:i]
	}
	detail = strings.ToValidUTF8(detail, "\uFFFD")
	if len(detail) <= maxDetail {
		return detail
	}
	end := maxDetail
	for end > 0 && !utf8.RuneStart(detail[end]) {
		end--
	}
	return detail[:end]
}

// Clear records that the failure of the kind ended. When the last kind
// ends, Clear asks Run to send a success. Clear only changes the state and
// returns at once.
func (m *Monitor) Clear(kind string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, lasts := m.kinds[kind]; !lasts {
		return
	}
	delete(m.kinds, kind)
	if len(m.kinds) == 0 {
		m.markPending()
	}
}

// markPending must be called with mu held.
func (m *Monitor) markPending() {
	m.pending = true
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

// Run sends the current state right after it starts, then after each
// interval of the settings. It sends a change that Fail or Clear asks for
// at once, but never sooner than settings.MinMonitorGap after the last
// notification, so that the monitor takes every notification. That gap is
// also the shortest interval. Run reads the settings at each wait, and no wait
// is longer than the gap, so a changed interval is used without a restart and
// without waiting for the end of the old one. Run returns ctx.Err().
func (m *Monitor) Run(ctx context.Context) error {
	last := m.clock.Now()
	m.send(ctx)
	for {
		m.mu.Lock()
		pending := m.pending
		m.mu.Unlock()

		next := last.Add(max(m.settings.Current().Monitor.Interval, settings.MinMonitorGap))
		if pending {
			next = last.Add(settings.MinMonitorGap)
		}
		now := m.clock.Now()
		if !now.Before(next) {
			// A send with a done context fails, and a normal stop must not
			// record that as an error.
			if err := ctx.Err(); err != nil {
				return err
			}
			m.send(ctx)
			last = now
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.changed:
		case <-m.clock.After(min(next.Sub(now), settings.MinMonitorGap)):
		}
	}
}

// send sends the current state. A notifier error is recorded, and the next
// notification goes out at its planned time. An error after ctx ended is not
// recorded, because the stop of the service ended the request.
func (m *Monitor) send(ctx context.Context) {
	m.mu.Lock()
	lines := make([]string, 0, len(m.kinds))
	for _, kind := range slices.Sorted(maps.Keys(m.kinds)) {
		line := kind
		if detail := m.kinds[kind]; detail != "" {
			line += ": " + detail
		}
		lines = append(lines, line)
	}
	// This notification sends every change so far, so a signal of those
	// changes must not wake Run again.
	m.pending = false
	select {
	case <-m.changed:
	default:
	}
	m.mu.Unlock()

	var err error
	if len(lines) == 0 {
		err = m.notifier.Success(ctx)
	} else {
		err = m.notifier.Fail(ctx, strings.Join(lines, "\n"))
	}
	if err != nil && ctx.Err() == nil {
		m.record(ctx, slog.LevelError, "monitor notify failed", "error", err)
	}
}

// record logs msg at the time of the Clock.
func (m *Monitor) record(ctx context.Context, level slog.Level, msg string, args ...any) {
	h := m.logger.Handler()
	if !h.Enabled(ctx, level) {
		return
	}
	r := slog.NewRecord(m.clock.Now(), level, msg, 0)
	r.Add(args...)
	_ = h.Handle(ctx, r)
}
