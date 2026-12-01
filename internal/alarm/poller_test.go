package alarm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mkuri/press-start/internal/core/calendar"
	"github.com/mkuri/press-start/internal/core/monitor"
	"github.com/mkuri/press-start/internal/core/settings"
)

var _ EventSource = (*Poller)(nil)

type sourceCall struct {
	at        time.Time
	calendars []string
	from, to  time.Time
}

type sourceResult struct {
	events []calendar.Event
	err    error
}

// bubbleClock tells the fake time of a synctest bubble, moved so that the
// bubble begins at start. It moves also while a read is stuck, and the
// timeout of a read runs on the same time.
type bubbleClock struct {
	start time.Time
	base  time.Time
}

func newBubbleClock(start time.Time) *bubbleClock {
	return &bubbleClock{start: start, base: time.Now()}
}

func (c *bubbleClock) Now() time.Time                         { return c.start.Add(time.Since(c.base)) }
func (c *bubbleClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// fakeSource answers each read with the next result. After the last result,
// it repeats the last one. With stuckFirst, the first read takes no result
// and does not answer until it is stopped. With takes, each read takes that
// long and ignores a stop.
type fakeSource struct {
	clock      Clock
	stuckFirst bool
	takes      time.Duration
	results    []sourceResult
	calls      []sourceCall
}

func (s *fakeSource) Events(ctx context.Context, calendars []string, from, to time.Time) ([]calendar.Event, error) {
	s.calls = append(s.calls, sourceCall{at: s.clock.Now(), calendars: calendars, from: from, to: to})
	time.Sleep(s.takes)
	n := len(s.calls)
	if s.stuckFirst {
		if n == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		n--
	}
	r := s.results[min(n, len(s.results))-1]
	return r.events, r.err
}

// silentSource never answers. It returns only when the read is stopped.
type silentSource struct{}

func (silentSource) Events(ctx context.Context, _ []string, _, _ time.Time) ([]calendar.Event, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// stillClock never moves and never fires.
type stillClock struct{ now time.Time }

func (c stillClock) Now() time.Time                     { return c.now }
func (stillClock) After(time.Duration) <-chan time.Time { return nil }

type pollerLogLine struct {
	Level        string `json:"level"`
	Msg          string `json:"msg"`
	Error        string `json:"error"`
	TokenExpired bool   `json:"token_expired"`
}

// runPoller runs a Poller on the fake time of a bubble from start to end.
func runPoller(t *testing.T, start, end time.Time, current func(now time.Time) settings.Calendar, src *fakeSource) (*Poller, []pollerLogLine) {
	t.Helper()
	var p *Poller
	var log bytes.Buffer
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(end.Sub(start), cancel)
		clock := newBubbleClock(start)
		src.clock = clock
		p = &Poller{
			Clock: clock,
			Settings: sourceFunc(func() settings.Settings {
				return settings.Settings{Calendar: current(clock.Now())}
			}),
			Source:   src,
			Logger:   slog.New(slog.NewJSONHandler(&log, nil)),
			Location: tokyo,
		}
		if err := p.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run = %v, want %v", err, context.Canceled)
		}
	})
	var lines []pollerLogLine
	sc := bufio.NewScanner(&log)
	for sc.Scan() {
		var l pollerLogLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		lines = append(lines, l)
	}
	return p, lines
}

func calendarEvery(interval time.Duration) func(time.Time) settings.Calendar {
	return func(time.Time) settings.Calendar {
		return settings.Calendar{LeadTime: 10 * time.Minute, ReadInterval: interval}
	}
}

func checkReads(t *testing.T, src *fakeSource, want []time.Time) {
	t.Helper()
	var got []time.Time
	for _, c := range src.calls {
		got = append(got, c.at)
	}
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("reads at %v, want %v", got, want)
	}
}

func TestPollerKeepsLastEventsAfterFailure(t *testing.T) {
	event := []calendar.Event{{Start: at(14, 7, 0, 0)}}
	failed := sourceResult{err: errors.New("connection refused")}
	tests := []struct {
		name     string
		results  []sourceResult
		failures int
		wake     time.Time
	}{
		{"events read before", []sourceResult{{events: event}, failed}, 2, at(14, 6, 50, 0)},
		{"no events read", []sourceResult{failed}, 3, at(14, 7, 30, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reads at 05:00, 05:15, and 05:30.
			p, lines := runPoller(t, at(14, 5, 0, 0), at(14, 5, 40, 0), calendarEvery(15*time.Minute), &fakeSource{results: tt.results})
			var failures int
			for _, l := range lines {
				if l.Msg != "calendar read failed" {
					t.Errorf("unexpected log line %+v", l)
					continue
				}
				failures++
				if l.Level != "ERROR" || l.Error != "connection refused" || l.TokenExpired {
					t.Errorf("failure line = %+v, want ERROR with the error", l)
				}
			}
			if failures != tt.failures {
				t.Errorf("calendar read failed lines = %d, want %d", failures, tt.failures)
			}

			f := runSchedulerEvents(t, at(14, 6, 0, 0), at(14, 8, 0, 0), func(time.Time) settings.Settings {
				return settings.Settings{Alarm: alarmAt(7, 30), Calendar: settings.Calendar{LeadTime: 10 * time.Minute}}
			}, p, &fakePlayer{})
			plays := f.player.plays()
			if len(plays) != 1 {
				t.Fatalf("Play calls = %d, want 1: %+v", len(plays), plays)
			}
			checkStart(t, plays[0].at, tt.wake)
		})
	}
}

func TestPollerExpiredTokenWaitsNormalInterval(t *testing.T) {
	expired := sourceResult{err: fmt.Errorf("google: %w", calendar.ErrTokenExpired)}
	src := &fakeSource{results: []sourceResult{expired}}
	_, lines := runPoller(t, at(14, 5, 0, 0), at(14, 5, 40, 0), calendarEvery(15*time.Minute), src)
	want := []time.Time{at(14, 5, 0, 0), at(14, 5, 15, 0), at(14, 5, 30, 0)}
	checkReads(t, src, want)
	if len(lines) != 3 {
		t.Fatalf("log = %+v, want 3 lines", lines)
	}
	for _, l := range lines {
		if l.Msg != "calendar read failed" || !l.TokenExpired {
			t.Errorf("log line = %+v, want calendar read failed with token_expired", l)
		}
	}
}

func TestPollerNeverAnsweringSourceStillRings(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &Poller{
		Clock: stillClock{now: at(14, 6, 0, 0)},
		Settings: sourceFunc(func() settings.Settings {
			return settings.Settings{Calendar: settings.Calendar{ReadInterval: 15 * time.Minute}}
		}),
		Source:   silentSource{},
		Logger:   slog.New(slog.DiscardHandler),
		Location: tokyo,
	}
	done := make(chan error)
	go func() { done <- p.Run(ctx) }()

	clock := &fakeClock{now: at(14, 6, 0, 0), end: at(14, 7, 0, 0), cancel: cancel}
	player := &fakePlayer{clock: clock}
	s := &Scheduler{
		Clock: clock,
		Settings: sourceFunc(func() settings.Settings {
			return settings.Settings{Alarm: alarmAt(6, 30), Calendar: settings.Calendar{LeadTime: 10 * time.Minute}}
		}),
		Events:   p,
		Player:   player,
		Logger:   slog.New(slog.DiscardHandler),
		Location: tokyo,
	}
	if err := s.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Scheduler.Run = %v, want %v", err, context.Canceled)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Poller.Run = %v, want %v", err, context.Canceled)
	}
	plays := player.plays()
	if len(plays) != 1 {
		t.Fatalf("Play calls = %d, want 1: %+v", len(plays), plays)
	}
	checkStart(t, plays[0].at, at(14, 6, 30, 0))
}

func TestPollerPassesCalendarsAndDays(t *testing.T) {
	tests := []struct {
		name      string
		calendars []string
	}{
		{"listed calendars", []string{"primary", "team@example.com"}},
		{"no list", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeSource{results: []sourceResult{{}}}
			runPoller(t, at(14, 23, 50, 0), at(15, 0, 0, 0), func(time.Time) settings.Calendar {
				return settings.Calendar{ReadInterval: 15 * time.Minute, Calendars: tt.calendars}
			}, src)
			if len(src.calls) != 1 {
				t.Fatalf("reads = %+v, want 1", src.calls)
			}
			c := src.calls[0]
			if !slices.Equal(c.calendars, tt.calendars) {
				t.Errorf("calendars = %q, want %q", c.calendars, tt.calendars)
			}
			if !c.from.Equal(at(14, 0, 0, 0)) || !c.to.Equal(at(16, 0, 0, 0)) {
				t.Errorf("read from %v to %v, want from %v to %v", c.from, c.to, at(14, 0, 0, 0), at(16, 0, 0, 0))
			}
		})
	}
}

func TestPollerUsesChangedReadInterval(t *testing.T) {
	src := &fakeSource{results: []sourceResult{{}}}
	runPoller(t, at(14, 5, 0, 0), at(14, 6, 12, 0), func(now time.Time) settings.Calendar {
		if now.Before(at(14, 5, 30, 0)) {
			return settings.Calendar{ReadInterval: 15 * time.Minute}
		}
		return settings.Calendar{ReadInterval: 20 * time.Minute}
	}, src)
	want := []time.Time{at(14, 5, 0, 0), at(14, 5, 15, 0), at(14, 5, 30, 0), at(14, 5, 50, 0), at(14, 6, 10, 0)}
	checkReads(t, src, want)
}

func TestPollerKeepsIntervalAfterStuckRead(t *testing.T) {
	src := &fakeSource{stuckFirst: true, results: []sourceResult{{events: []calendar.Event{{Start: at(14, 7, 0, 0)}}}}}
	p, lines := runPoller(t, at(14, 5, 0, 0), at(14, 5, 40, 0), calendarEvery(15*time.Minute), src)
	checkReads(t, src, []time.Time{at(14, 5, 0, 0), at(14, 5, 15, 0), at(14, 5, 30, 0)})
	if len(lines) != 1 || lines[0].Msg != "calendar read failed" || lines[0].Error != context.DeadlineExceeded.Error() {
		t.Errorf("log = %+v, want one calendar read failed with %q", lines, context.DeadlineExceeded)
	}
	if got := p.Events(); len(got) != 1 {
		t.Errorf("Events = %+v, want the event of the second read", got)
	}
}

func TestPollerKeepsIntervalWithSlowRead(t *testing.T) {
	src := &fakeSource{takes: 5 * time.Minute, results: []sourceResult{{}}}
	_, lines := runPoller(t, at(14, 5, 0, 0), at(14, 5, 40, 0), calendarEvery(15*time.Minute), src)
	checkReads(t, src, []time.Time{at(14, 5, 0, 0), at(14, 5, 15, 0), at(14, 5, 30, 0)})
	if len(lines) != 0 {
		t.Errorf("log = %+v, want none", lines)
	}
}

func TestPollerStartsNoReadAfterStop(t *testing.T) {
	// The read returns after the stop and after the interval. select picks a
	// ready case at random, so one run alone could pass by chance.
	for range 50 {
		src := &fakeSource{takes: 16 * time.Minute, results: []sourceResult{{}}}
		runPoller(t, at(14, 5, 0, 0), at(14, 5, 5, 0), calendarEvery(15*time.Minute), src)
		checkReads(t, src, []time.Time{at(14, 5, 0, 0)})
	}
}

func TestPollerUsesDefaultReadInterval(t *testing.T) {
	for _, interval := range []time.Duration{0, -time.Minute} {
		t.Run(interval.String(), func(t *testing.T) {
			src := &fakeSource{results: []sourceResult{{}}}
			runPoller(t, at(14, 5, 0, 0), at(14, 5, 20, 0), calendarEvery(interval), src)
			checkReads(t, src, []time.Time{at(14, 5, 0, 0), at(14, 5, 0, 0).Add(settings.DefaultReadInterval)})
		})
	}
}

func TestPollerNeedsLocation(t *testing.T) {
	src := &fakeSource{results: []sourceResult{{}}, clock: stillClock{now: at(14, 5, 0, 0)}}
	p := &Poller{
		Clock:    src.clock,
		Settings: sourceFunc(func() settings.Settings { return settings.Settings{} }),
		Source:   src,
		Logger:   slog.New(slog.DiscardHandler),
	}
	if err := p.Run(t.Context()); err == nil {
		t.Error("Run: got no error")
	}
	if len(src.calls) != 0 {
		t.Errorf("reads = %+v, want none", src.calls)
	}
}

// sentNotification is one notification. The body of a success is empty.
type sentNotification struct {
	at   time.Time
	fail bool
	body string
}

// recordingNotifier records each notification.
type recordingNotifier struct {
	clock Clock
	sent  []sentNotification
}

func (n *recordingNotifier) Success(context.Context) error {
	n.sent = append(n.sent, sentNotification{at: n.clock.Now()})
	return nil
}

func (n *recordingNotifier) Fail(_ context.Context, body string) error {
	n.sent = append(n.sent, sentNotification{at: n.clock.Now(), fail: true, body: body})
	return nil
}

// runReportingPoller runs a Poller that reports to a Monitor, on the fake
// time of a bubble from 05:00. The Poller reads every 15 minutes and stops
// after pollFor. The Monitor notifies every 10 minutes and stops one minute
// later, so a report of the stop would be sent.
func runReportingPoller(t *testing.T, pollFor time.Duration, calendars []string, src *fakeSource) []sentNotification {
	t.Helper()
	notifier := &recordingNotifier{}
	synctest.Test(t, func(t *testing.T) {
		clock := newBubbleClock(at(14, 5, 0, 0))
		src.clock = clock
		notifier.clock = clock
		source := sourceFunc(func() settings.Settings {
			return settings.Settings{
				Calendar: settings.Calendar{ReadInterval: 15 * time.Minute, Calendars: calendars},
				Monitor:  settings.Monitor{Interval: 10 * time.Minute},
			}
		})
		logger := slog.New(slog.DiscardHandler)
		m := monitor.New(clock, source, notifier, logger)
		monitorCtx, stopMonitor := context.WithTimeout(t.Context(), pollFor+time.Minute)
		defer stopMonitor()
		done := make(chan error, 1)
		go func() { done <- m.Run(monitorCtx) }()
		// The first notification goes out before the first read.
		synctest.Wait()

		pollCtx, stopPoller := context.WithTimeout(t.Context(), pollFor)
		defer stopPoller()
		p := &Poller{
			Clock:    clock,
			Settings: source,
			Source:   src,
			Reporter: m,
			Logger:   logger,
			Location: tokyo,
		}
		if err := p.Run(pollCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Poller.Run = %v, want %v", err, context.DeadlineExceeded)
		}
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Monitor.Run = %v, want %v", err, context.DeadlineExceeded)
		}
	})
	return notifier.sent
}

func checkNotifications(t *testing.T, got, want []sentNotification) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b sentNotification) bool {
		return a.at.Equal(b.at) && a.fail == b.fail && a.body == b.body
	}) {
		t.Errorf("notifications = %+v, want %+v", got, want)
	}
}

func TestPollerReportsFailureUntilGoodRead(t *testing.T) {
	// Reads at 05:00, 05:15, and 05:30. A new failure is sent once the
	// shortest gap after the first notification is over. The end of it is
	// sent right away, before the regular notification at 05:30:12.
	src := &fakeSource{results: []sourceResult{
		{err: errors.New("connection refused")},
		{err: fmt.Errorf("google: %w", calendar.ErrTokenExpired)},
		{},
	}}
	got := runReportingPoller(t, 34*time.Minute, nil, src)
	checkNotifications(t, got, []sentNotification{
		{at: at(14, 5, 0, 0)},
		{at: at(14, 5, 0, 12), fail: true, body: "calendar read failed: connection refused"},
		{at: at(14, 5, 10, 12), fail: true, body: "calendar read failed: connection refused"},
		{at: at(14, 5, 20, 12), fail: true, body: "calendar read failed: google: calendar: token expired or revoked"},
		{at: at(14, 5, 30, 0)},
	})
}

func TestPollerReportsExpiredToken(t *testing.T) {
	src := &fakeSource{results: []sourceResult{{err: calendar.ErrTokenExpired}}}
	got := runReportingPoller(t, 4*time.Minute, nil, src)
	checkNotifications(t, got, []sentNotification{
		{at: at(14, 5, 0, 0)},
		{at: at(14, 5, 0, 12), fail: true, body: "calendar read failed: calendar: token expired or revoked"},
	})
}

func TestPollerReportsNoFailureOnStop(t *testing.T) {
	src := &fakeSource{stuckFirst: true, results: []sourceResult{{}}}
	got := runReportingPoller(t, 4*time.Minute, nil, src)
	checkNotifications(t, got, []sentNotification{{at: at(14, 5, 0, 0)}})
}

func TestPollerReportHidesCalendarIDs(t *testing.T) {
	const (
		id     = "team#1@example.com"
		longer = "team#1@example.com.test"
		spaced = "téam (a)@example.com"
	)
	ids := []string{id, longer, spaced, ""}
	tests := []struct {
		name string
		text string
		want string
	}{
		{"no ID", "connection refused", "connection refused"},
		{"plain", "read " + id + ": not found", "read [calendar ID]: not found"},
		{"path escaped", "GET /calendars/" + url.PathEscape(id) + "/events", "GET /calendars/[calendar ID]/events"},
		{"query escaped", "GET /events?id=" + url.QueryEscape(id) + "&n=1", "GET /events?id=[calendar ID]&n=1"},
		{"lower-case escapes", "id=" + strings.ToLower(url.QueryEscape(spaced)), "id=[calendar ID]"},
		{"escaped twice", "id=" + url.QueryEscape(url.QueryEscape(id)), "id=[calendar ID]"},
		{"special characters", "read " + spaced, "read [calendar ID]"},
		{"path escaped special characters", "read " + url.PathEscape(spaced), "read [calendar ID]"},
		{"ID that starts with another ID", "read " + longer + ", " + id, "read [calendar ID], [calendar ID]"},
		{"other letter case", "read Team#1@Example.com", "read [calendar ID]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeSource{results: []sourceResult{{err: errors.New(tt.text)}}}
			got := runReportingPoller(t, 4*time.Minute, ids, src)
			checkNotifications(t, got, []sentNotification{
				{at: at(14, 5, 0, 0)},
				{at: at(14, 5, 0, 12), fail: true, body: "calendar read failed: " + tt.want},
			})
		})
	}
}
