package alarm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mkuri/press-start/internal/brief"
	"github.com/mkuri/press-start/internal/core/calendar"
	"github.com/mkuri/press-start/internal/core/settings"
)

var _ Briefer = (*brief.Briefer)(nil)

// soundLength is the length of the alarm sound in the briefing tests.
const soundLength = 3 * time.Minute

// briefCall is one call of a briefPlayer.
type briefCall struct {
	name  string
	at    time.Time
	audio string
}

// briefPlayer takes the length of the sound on the fake time of a bubble,
// then returns playErr. PlayOnce takes playOnceTakes. With stopInPlay, Play
// stops the service in the middle of the sound. With playOnceStuck, PlayOnce
// returns only when its ctx ends, as a stuck mpv.
type briefPlayer struct {
	clock         Clock
	stopInPlay    context.CancelFunc
	playErr       error
	playOnceErr   error
	playOnceTakes time.Duration
	playOnceStuck bool
	calls         []briefCall
}

func (p *briefPlayer) SetVolume(context.Context, int) error {
	p.calls = append(p.calls, briefCall{name: "SetVolume", at: p.clock.Now()})
	return nil
}

func (p *briefPlayer) Play(ctx context.Context, file string, length time.Duration) error {
	p.calls = append(p.calls, briefCall{name: "Play", at: p.clock.Now()})
	if p.stopInPlay != nil {
		time.Sleep(length / 2)
		p.stopInPlay()
		return fmt.Errorf("alsa: play %s: %w", file, ctx.Err())
	}
	time.Sleep(length)
	return p.playErr
}

func (p *briefPlayer) PlayOnce(ctx context.Context, audio io.Reader) error {
	data, err := io.ReadAll(audio)
	if err != nil {
		return err
	}
	p.calls = append(p.calls, briefCall{name: "PlayOnce", at: p.clock.Now(), audio: string(data)})
	if p.playOnceStuck {
		<-ctx.Done()
		return fmt.Errorf("alsa: play once: %w", ctx.Err())
	}
	time.Sleep(p.playOnceTakes)
	return p.playOnceErr
}

func (p *briefPlayer) names() []string {
	var names []string
	for _, c := range p.calls {
		names = append(names, c.name)
	}
	return names
}

// fakeBriefer takes takes on the fake time of a bubble, then returns its
// briefing and err. With never, it answers only when ctx ends, as a speech
// engine that does not answer.
type fakeBriefer struct {
	clock    Clock
	takes    time.Duration
	never    bool
	briefing brief.Briefing
	err      error

	mu        sync.Mutex
	started   []time.Time
	styleIDs  []int
	events    [][]calendar.Event
	soundEnds []time.Time
	cancelled []time.Time
}

func (b *fakeBriefer) Prepare(ctx context.Context, styleID int, events []calendar.Event, soundEnd time.Time) (brief.Briefing, error) {
	b.mu.Lock()
	b.started = append(b.started, b.clock.Now())
	b.styleIDs = append(b.styleIDs, styleID)
	b.events = append(b.events, events)
	b.soundEnds = append(b.soundEnds, soundEnd)
	b.mu.Unlock()
	var wait <-chan time.Time
	if !b.never {
		wait = time.After(b.takes)
	}
	select {
	case <-wait:
		return b.briefing, b.err
	case <-ctx.Done():
		b.mu.Lock()
		b.cancelled = append(b.cancelled, b.clock.Now())
		b.mu.Unlock()
		return brief.Briefing{}, ctx.Err()
	}
}

type briefLine struct {
	Time   time.Time `json:"time"`
	Level  string    `json:"level"`
	Msg    string    `json:"msg"`
	Text   string    `json:"text"`
	Error  string    `json:"error"`
	Reason string    `json:"reason"`
}

// briefingRun is the result of runBriefing.
type briefingRun struct {
	player  *briefPlayer
	briefer *fakeBriefer
	lines   []briefLine
}

// soundStart is the start of the alarm sound in runBriefing.
var soundStart = at(14, 6, 30, 0)

// runBriefing runs a Scheduler in a bubble from 06:30 for runFor, with an
// alarm at 06:30. setup prepares the player and the briefer. Call it inside
// synctest.Test.
func runBriefing(t *testing.T, b settings.Brief, runFor time.Duration, setup func(cancel context.CancelFunc, p *briefPlayer, br *fakeBriefer)) briefingRun {
	t.Helper()
	a := alarmAt(6, 30)
	a.Length = soundLength
	return runBriefingWith(t, soundStart, settings.Settings{Alarm: a, Brief: b}, nil, runFor, setup)
}

// runBriefingWith runs a Scheduler in a bubble from start for runFor, with
// the settings current. events gives the events at the time of the clock;
// nil means no events. Call it inside synctest.Test.
func runBriefingWith(t *testing.T, start time.Time, current settings.Settings, events func(now time.Time) []calendar.Event, runFor time.Duration, setup func(cancel context.CancelFunc, p *briefPlayer, br *fakeBriefer)) briefingRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newBubbleClock(start)
	player := &briefPlayer{clock: clock, playOnceTakes: 10 * time.Second}
	briefer := &fakeBriefer{clock: clock, briefing: brief.Briefing{Text: "briefing text", Audio: []byte("RIFF....WAVE")}}
	setup(cancel, player, briefer)
	var log bytes.Buffer
	s := &Scheduler{
		Clock:    clock,
		Settings: sourceFunc(func() settings.Settings { return current }),
		Player:   player,
		Briefer:  briefer,
		Logger:   slog.New(slog.NewJSONHandler(&log, nil)),
		Location: tokyo,
	}
	if events != nil {
		s.Events = eventsFunc(func() []calendar.Event { return events(clock.Now()) })
	}
	time.AfterFunc(runFor, cancel)
	if err := s.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want %v", err, context.Canceled)
	}
	synctest.Wait()

	var lines []briefLine
	sc := bufio.NewScanner(&log)
	for sc.Scan() {
		var l briefLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		if l.Msg != "wake time decided" {
			lines = append(lines, l)
		}
	}
	return briefingRun{player: player, briefer: briefer, lines: lines}
}

func (r briefingRun) msgs() []string {
	var msgs []string
	for _, l := range r.lines {
		msgs = append(msgs, l.Msg)
	}
	return msgs
}

func (r briefingRun) line(t *testing.T, msg string) briefLine {
	t.Helper()
	for _, l := range r.lines {
		if l.Msg == msg {
			return l
		}
	}
	t.Fatalf("no record %q in %q", msg, r.msgs())
	return briefLine{}
}

func TestSchedulerPlaysBriefingAfterSound(t *testing.T) {
	tests := []struct {
		name  string
		takes time.Duration
		// wantAt is the start of the briefing after the end of the sound.
		wantAt time.Duration
	}{
		{"ready during the sound", 20 * time.Second, 0},
		{"ready after the sound", soundLength + 20*time.Second, 20 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := settings.Brief{StyleID: 3, MaxSpeechWait: 30 * time.Second}
				r := runBriefing(t, b, 10*time.Minute, func(_ context.CancelFunc, _ *briefPlayer, br *fakeBriefer) {
					br.takes = tt.takes
				})

				want := []string{"SetVolume", "Play", "PlayOnce"}
				if got := r.player.names(); !slices.Equal(got, want) {
					t.Fatalf("player calls = %q, want %q", got, want)
				}
				soundEnd := r.player.calls[1].at.Add(soundLength)
				once := r.player.calls[2]
				if !once.at.Equal(soundEnd.Add(tt.wantAt)) {
					t.Errorf("PlayOnce at %v, want %v", once.at, soundEnd.Add(tt.wantAt))
				}
				if once.audio != "RIFF....WAVE" {
					t.Errorf("PlayOnce audio = %q, want the prepared audio", once.audio)
				}
				if len(r.briefer.started) != 1 || r.briefer.started[0].After(r.player.calls[1].at) {
					t.Errorf("Prepare started at %v, want once, at the start of the sound %v", r.briefer.started, r.player.calls[1].at)
				}
				if !slices.Equal(r.briefer.styleIDs, []int{3}) {
					t.Errorf("Prepare style IDs = %v, want [3]", r.briefer.styleIDs)
				}

				wantMsgs := []string{"alarm sound started", "alarm sound ended", "briefing started", "briefing ended"}
				if got := r.msgs(); !slices.Equal(got, wantMsgs) {
					t.Fatalf("records = %q, want %q", got, wantMsgs)
				}
				started := r.line(t, "briefing started")
				if started.Text != "briefing text" {
					t.Errorf("briefing started text = %q, want %q", started.Text, "briefing text")
				}
				if !started.Time.Equal(once.at) {
					t.Errorf("briefing started at %v, want %v", started.Time, once.at)
				}
				if ended := r.line(t, "briefing ended"); !ended.Time.Equal(once.at.Add(10 * time.Second)) {
					t.Errorf("briefing ended at %v, want %v", ended.Time, once.at.Add(10*time.Second))
				}
			})
		})
	}
}

func TestSchedulerSkipsFailedBriefing(t *testing.T) {
	speechErr := errors.New("synthesize the briefing: engine down")
	playErr := errors.New("mpv exited")
	tests := []struct {
		name      string
		setup     func(p *briefPlayer, br *fakeBriefer)
		wantCalls []string
		wantErr   string
	}{
		{
			name:      "speech fails",
			setup:     func(_ *briefPlayer, br *fakeBriefer) { br.err = speechErr },
			wantCalls: []string{"SetVolume", "Play"},
			wantErr:   speechErr.Error(),
		},
		{
			name:      "play fails",
			setup:     func(p *briefPlayer, _ *fakeBriefer) { p.playOnceErr = playErr },
			wantCalls: []string{"SetVolume", "Play", "PlayOnce"},
			wantErr:   playErr.Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := settings.Brief{MaxSpeechWait: 30 * time.Second}
				r := runBriefing(t, b, 10*time.Minute, func(_ context.CancelFunc, p *briefPlayer, br *fakeBriefer) {
					br.takes = time.Second
					tt.setup(p, br)
				})
				if got := r.player.names(); !slices.Equal(got, tt.wantCalls) {
					t.Errorf("player calls = %q, want %q", got, tt.wantCalls)
				}
				failed := r.line(t, "briefing failed")
				if failed.Level != "ERROR" || failed.Error != tt.wantErr {
					t.Errorf("briefing failed = %+v, want level ERROR, error %q", failed, tt.wantErr)
				}
				if got := r.msgs(); slices.Contains(got, "briefing ended") {
					t.Errorf("records = %q, want no briefing ended", got)
				}
			})
		})
	}
}

func TestSchedulerSkipsBriefingNotReadyInTime(t *testing.T) {
	tests := []struct {
		name    string
		maxWait time.Duration
		never   bool
		takes   time.Duration
	}{
		{"speech never answers", 30 * time.Second, true, 0},
		{"no wait", 0, false, soundLength + time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := settings.Brief{MaxSpeechWait: tt.maxWait}
				// The run ends 1 second after the wait, so a wakeUp that
				// still waits for the speech records nothing in time.
				runFor := soundLength + tt.maxWait + time.Second
				r := runBriefing(t, b, runFor, func(_ context.CancelFunc, _ *briefPlayer, br *fakeBriefer) {
					br.never, br.takes = tt.never, tt.takes
				})
				if got, want := r.player.names(), []string{"SetVolume", "Play"}; !slices.Equal(got, want) {
					t.Errorf("player calls = %q, want %q", got, want)
				}
				deadline := soundStart.Add(soundLength + tt.maxWait)
				failed := r.line(t, "briefing failed")
				if !failed.Time.Equal(deadline) {
					t.Errorf("briefing failed at %v, want %v", failed.Time, deadline)
				}
				if failed.Error == "" {
					t.Error("briefing failed has no error")
				}
				if len(r.briefer.cancelled) != 1 || !r.briefer.cancelled[0].Equal(deadline) {
					t.Errorf("Prepare cancelled at %v, want once at %v", r.briefer.cancelled, deadline)
				}
			})
		})
	}
}

func TestSchedulerStopDuringSoundPlaysNoBriefing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := settings.Brief{MaxSpeechWait: 30 * time.Second}
		r := runBriefing(t, b, 10*time.Minute, func(cancel context.CancelFunc, p *briefPlayer, br *fakeBriefer) {
			p.stopInPlay = cancel
			br.takes = 20 * time.Second
		})
		if got, want := r.player.names(), []string{"SetVolume", "Play"}; !slices.Equal(got, want) {
			t.Errorf("player calls = %q, want %q", got, want)
		}
		want := []string{"alarm sound started", "alarm sound stopped", "alarm sound ended"}
		if got := r.msgs(); !slices.Equal(got, want) {
			t.Errorf("records = %q, want %q", got, want)
		}
	})
}

func TestSchedulerPlaysBriefingAfterFailedSound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := settings.Brief{MaxSpeechWait: 30 * time.Second}
		r := runBriefing(t, b, 10*time.Minute, func(_ context.CancelFunc, p *briefPlayer, br *fakeBriefer) {
			p.playErr = errors.New("mpv exited")
			br.takes = 20 * time.Second
		})
		if got, want := r.player.names(), []string{"SetVolume", "Play", "PlayOnce"}; !slices.Equal(got, want) {
			t.Errorf("player calls = %q, want %q", got, want)
		}
		want := []string{"alarm sound started", "play failed", "alarm sound ended", "briefing started", "briefing ended"}
		if got := r.msgs(); !slices.Equal(got, want) {
			t.Errorf("records = %q, want %q", got, want)
		}
	})
}

func TestSchedulerStopDuringBriefingRecordsStop(t *testing.T) {
	tests := []struct {
		name string
		// runFor is the time from the start of the sound to the stop.
		runFor    time.Duration
		never     bool
		wantCalls []string
	}{
		{"stop during the wait", soundLength + 10*time.Second, true, []string{"SetVolume", "Play"}},
		{"stop during the play", soundLength + 20*time.Second, false, []string{"SetVolume", "Play", "PlayOnce"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := settings.Brief{MaxSpeechWait: 30 * time.Second}
				r := runBriefing(t, b, tt.runFor, func(_ context.CancelFunc, p *briefPlayer, br *fakeBriefer) {
					p.playOnceStuck = true
					br.never, br.takes = tt.never, 20*time.Second
				})
				if got := r.player.names(); !slices.Equal(got, tt.wantCalls) {
					t.Errorf("player calls = %q, want %q", got, tt.wantCalls)
				}
				stopped := r.line(t, "briefing stopped")
				if !stopped.Time.Equal(soundStart.Add(tt.runFor)) || stopped.Reason != "service stopping" {
					t.Errorf("briefing stopped = %+v, want at %v with reason service stopping", stopped, soundStart.Add(tt.runFor))
				}
				if got := r.msgs(); slices.Contains(got, "briefing failed") || slices.Contains(got, "briefing ended") {
					t.Errorf("records = %q, want no briefing failed and no briefing ended", got)
				}
			})
		})
	}
}

func TestSchedulerStuckBriefingPlayEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := settings.Brief{MaxSpeechWait: 30 * time.Second}
		// The run ends 1 second after the limit, so a wakeUp that still
		// waits for the player records nothing in time.
		runFor := soundLength + briefingPlayLimit + time.Second
		r := runBriefing(t, b, runFor, func(_ context.CancelFunc, p *briefPlayer, br *fakeBriefer) {
			p.playOnceStuck = true
			br.takes = 20 * time.Second
		})
		failed := r.line(t, "briefing failed")
		if want := soundStart.Add(soundLength + briefingPlayLimit); !failed.Time.Equal(want) {
			t.Errorf("briefing failed at %v, want %v", failed.Time, want)
		}
		if !strings.Contains(failed.Error, context.DeadlineExceeded.Error()) {
			t.Errorf("briefing failed error = %q, want the deadline", failed.Error)
		}
	})
}

func TestSchedulerBriefsCountedEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := calendar.Event{Start: at(14, 7, 0, 0), Title: "Made-up meeting"}
		second := calendar.Event{Start: at(14, 7, 10, 0), Title: "Made-up later event"}
		events := []calendar.Event{
			second,
			{Start: at(14, 6, 40, 0), Title: "Made-up declined event", Declined: true},
			{Start: at(14, 6, 45, 0), Title: "Made-up free event", Free: true},
			{Start: at(14, 0, 0, 0), Title: "Made-up all-day event", AllDay: true},
			{Start: at(14, 2, 0, 0), Title: "Made-up night event"},
			{Start: at(14, 5, 0, 0), Title: "Made-up stale event"},
			first,
			{Start: at(15, 6, 50, 0), Title: "Made-up event of the next day"},
		}
		a := alarmAt(6, 30)
		a.Length = soundLength
		current := settings.Settings{Alarm: a, Brief: settings.Brief{MaxSpeechWait: 30 * time.Second}}
		r := runBriefingWith(t, soundStart, current, func(time.Time) []calendar.Event { return events }, 10*time.Minute, func(context.CancelFunc, *briefPlayer, *fakeBriefer) {})

		if len(r.briefer.events) != 1 {
			t.Fatalf("Prepare calls = %d, want 1", len(r.briefer.events))
		}
		if got, want := r.briefer.events[0], []calendar.Event{first, second}; !slices.Equal(got, want) {
			t.Errorf("Prepare events = %+v, want %+v", got, want)
		}
		soundEnd := r.briefer.soundEnds[0]
		if want := soundStart.Add(soundLength); !soundEnd.Equal(want) {
			t.Errorf("Prepare soundEnd = %v, want %v", soundEnd, want)
		}
		if soundEnd.Location() != tokyo {
			t.Errorf("Prepare soundEnd location = %v, want %v", soundEnd.Location(), tokyo)
		}
	})
}

// TestSchedulerLateRingCountsFromSoundStart checks that the minutes count
// from the start of the sound plus its length, also when the wake time is in
// the past when it is decided.
func TestSchedulerLateRingCountsFromSoundStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		added := at(14, 6, 40, 0)
		event := calendar.Event{Start: at(14, 6, 50, 0), Title: "Made-up meeting"}
		// No alarm setting. The event comes at 06:40, and its wake time is
		// 06:20.
		a := settings.Alarm{SoundFile: "alarm.mp3", Length: soundLength, Volume: 60}
		current := settings.Settings{
			Alarm:    a,
			Calendar: settings.Calendar{LeadTime: 30 * time.Minute},
			Brief:    settings.Brief{MaxSpeechWait: 30 * time.Second},
		}
		events := func(now time.Time) []calendar.Event {
			if now.Before(added) {
				return nil
			}
			return []calendar.Event{event}
		}
		r := runBriefingWith(t, at(14, 6, 0, 0), current, events, time.Hour, func(context.CancelFunc, *briefPlayer, *fakeBriefer) {})

		if got, want := r.player.names(), []string{"SetVolume", "Play", "PlayOnce"}; !slices.Equal(got, want) {
			t.Fatalf("player calls = %q, want %q", got, want)
		}
		if play := r.player.calls[1].at; !play.Equal(added) {
			t.Errorf("Play at %v, want %v", play, added)
		}
		if len(r.briefer.soundEnds) != 1 {
			t.Fatalf("Prepare calls = %d, want 1", len(r.briefer.soundEnds))
		}
		if got, want := r.briefer.soundEnds[0], added.Add(soundLength); !got.Equal(want) {
			t.Errorf("Prepare soundEnd = %v, want %v", got, want)
		}
		if got, want := r.briefer.events[0], []calendar.Event{event}; !slices.Equal(got, want) {
			t.Errorf("Prepare events = %+v, want %+v", got, want)
		}
	})
}
