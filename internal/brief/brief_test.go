package brief

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mkuri/press-start/internal/core/calendar"
)

type fakeSpeech struct {
	audio []byte
	err   error

	calls   int
	text    string
	styleID int
}

func (f *fakeSpeech) Synthesize(ctx context.Context, text string, styleID int) ([]byte, error) {
	f.calls++
	f.text = text
	f.styleID = styleID
	return f.audio, f.err
}

// noEventText returns the text of the template file of a day without
// events, so that the Japanese wording stays in that file only.
func noEventText(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("templates", noEventTemplate))
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	return strings.TrimSpace(string(data))
}

func TestPrepareNoEvent(t *testing.T) {
	speech := &fakeSpeech{audio: []byte("RIFF....WAVE")}
	b := &Briefer{Speech: speech}

	got, err := b.Prepare(context.Background(), 7, nil, time.Time{})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	want := noEventText(t)
	if want == "" {
		t.Fatal("the template of a day without events is empty")
	}
	if got.Text != want {
		t.Errorf("Text = %q, want %q", got.Text, want)
	}
	if !bytes.Equal(got.Audio, speech.audio) {
		t.Errorf("Audio = %q, want %q", got.Audio, speech.audio)
	}
	if speech.calls != 1 {
		t.Fatalf("Synthesize calls = %d, want 1", speech.calls)
	}
	if speech.text != got.Text {
		t.Errorf("Synthesize text = %q, want %q", speech.text, got.Text)
	}
	if speech.styleID != 7 {
		t.Errorf("Synthesize styleID = %d, want 7", speech.styleID)
	}
}

func TestPrepareSpeechError(t *testing.T) {
	speechErr := errors.New("engine down")
	b := &Briefer{Speech: &fakeSpeech{audio: []byte("partial"), err: speechErr}}

	got, err := b.Prepare(context.Background(), 0, []calendar.Event{{Start: time.Now(), Title: "Made-up meeting"}}, time.Now())
	if !errors.Is(err, speechErr) {
		t.Fatalf("Prepare error = %v, want %v", err, speechErr)
	}
	if strings.Contains(err.Error(), "Made-up meeting") {
		t.Errorf("error %q holds the text of the briefing", err)
	}
	if got.Text != "" || got.Audio != nil {
		t.Errorf("Briefing = %+v, want empty", got)
	}
}

func TestPrepareFirstEvent(t *testing.T) {
	tokyo := time.FixedZone("JST", 9*60*60)
	soundEnd := time.Date(2026, time.December, 14, 6, 33, 0, 0, tokyo)
	at := func(hour, minute, second int) time.Time {
		return time.Date(2026, time.December, 14, hour, minute, second, 0, tokyo)
	}
	later := calendar.Event{Start: at(9, 0, 0), Title: "Made-up later event"}
	tests := []struct {
		name   string
		events []calendar.Event
		want   firstEventData
	}{
		{"minutes left", []calendar.Event{{Start: at(7, 3, 0), Title: "Made-up meeting"}},
			firstEventData{Hour: 7, Minute: 3, Title: "Made-up meeting", MinutesLeft: 30}},
		{"minutes rounded down", []calendar.Event{{Start: at(7, 2, 59), Title: "Made-up meeting"}},
			firstEventData{Hour: 7, Minute: 2, Title: "Made-up meeting", MinutesLeft: 29}},
		{"on the hour", []calendar.Event{{Start: at(8, 0, 0), Title: "Made-up meeting"}},
			firstEventData{Hour: 8, Minute: 0, Title: "Made-up meeting", MinutesLeft: 87}},
		{"starts at the end of the sound", []calendar.Event{{Start: soundEnd, Title: "Made-up meeting"}},
			firstEventData{Hour: 6, Minute: 33, Title: "Made-up meeting", MinutesLeft: 0}},
		{"started 5 minutes ago", []calendar.Event{{Start: at(6, 28, 0), Title: "Made-up meeting"}},
			firstEventData{Hour: 6, Minute: 28, Title: "Made-up meeting", Started: true, MinutesAgo: 5}},
		{"started minutes ago rounded down", []calendar.Event{{Start: at(6, 27, 30), Title: "Made-up meeting"}},
			firstEventData{Hour: 6, Minute: 27, Title: "Made-up meeting", Started: true, MinutesAgo: 5}},
		{"started under a minute ago", []calendar.Event{{Start: at(6, 32, 30), Title: "Made-up meeting"}},
			firstEventData{Hour: 6, Minute: 32, Title: "Made-up meeting", Started: true, MinutesAgo: 0}},
		{"start in another time zone", []calendar.Event{{Start: at(7, 3, 0).UTC(), Title: "Made-up meeting"}},
			firstEventData{Hour: 7, Minute: 3, Title: "Made-up meeting", MinutesLeft: 30}},
		{"first of several", []calendar.Event{{Start: at(7, 3, 0), Title: "Made-up meeting"}, later},
			firstEventData{Hour: 7, Minute: 3, Title: "Made-up meeting", MinutesLeft: 30}},
		{"no title", []calendar.Event{{Start: at(7, 3, 0)}},
			firstEventData{Hour: 7, Minute: 3, MinutesLeft: 30}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			speech := &fakeSpeech{audio: []byte("RIFF....WAVE")}
			b := &Briefer{Speech: speech}

			got, err := b.Prepare(context.Background(), 7, tt.events, soundEnd)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			want, err := render(firstEventTemplate, tt.want)
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != want {
				t.Errorf("Text = %q, want %q", got.Text, want)
			}
			if speech.text != got.Text {
				t.Errorf("Synthesize text = %q, want %q", speech.text, got.Text)
			}
			// The template must say each value, not only take it.
			for _, part := range []string{tt.want.Title, strconv.Itoa(tt.want.Hour)} {
				if !strings.Contains(got.Text, part) {
					t.Errorf("Text = %q, want it to hold %q", got.Text, part)
				}
			}
			for _, n := range []int{tt.want.Minute, tt.want.MinutesLeft, tt.want.MinutesAgo} {
				if n != 0 && !strings.Contains(got.Text, strconv.Itoa(n)) {
					t.Errorf("Text = %q, want it to hold %d", got.Text, n)
				}
			}
			if strings.Contains(got.Text, later.Title) {
				t.Errorf("Text = %q, want only the first event", got.Text)
			}
		})
	}
}

// TestFirstEventTextTellsStartedApart keeps the text of an event that
// started apart from the text of an event to come, and each zero case apart
// from the others.
func TestFirstEventTextTellsStartedApart(t *testing.T) {
	texts := map[string]firstEventData{
		"5 minutes left":  {Hour: 7, Title: "Made-up meeting", MinutesLeft: 5},
		"5 minutes ago":   {Hour: 7, Title: "Made-up meeting", Started: true, MinutesAgo: 5},
		"0 minutes left":  {Hour: 7, Title: "Made-up meeting"},
		"0 minutes ago":   {Hour: 7, Title: "Made-up meeting", Started: true},
		"with a minute":   {Hour: 7, Minute: 5, Title: "Made-up meeting"},
		"without a title": {Hour: 7},
	}
	seen := map[string]string{}
	for name, data := range texts {
		text, err := render(firstEventTemplate, data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if other, ok := seen[text]; ok {
			t.Errorf("%s and %s give the same text %q", name, other, text)
		}
		seen[text] = name
	}
}

// TestGoFilesHoldNoJapanese keeps the wording of the briefing in the
// template files.
func TestGoFilesHoldNoJapanese(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, r := range string(data) {
			if r >= utf8.RuneSelf {
				t.Errorf("%s: non-ASCII character %q at byte %d", name, r, i)
				break
			}
		}
	}
}
