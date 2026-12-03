package brief

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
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

// update writes the golden files of the briefing texts again.
var update = flag.Bool("update", false, "write the golden files again")

// TestPrepareFirstEvent compares each text with a golden file under
// testdata, so that the Japanese wording of each case is checked outside the
// Go files.
func TestPrepareFirstEvent(t *testing.T) {
	tokyo := time.FixedZone("JST", 9*60*60)
	soundEnd := time.Date(2026, time.December, 14, 6, 33, 0, 0, tokyo)
	at := func(hour, minute, second int) []calendar.Event {
		return []calendar.Event{{Start: time.Date(2026, time.December, 14, hour, minute, second, 0, tokyo), Title: "Made-up meeting"}}
	}
	later := calendar.Event{Start: time.Date(2026, time.December, 14, 9, 0, 0, 0, tokyo), Title: "Made-up later event"}
	untitled := at(7, 3, 0)
	untitled[0].Title = ""
	otherZone := at(7, 3, 0)
	otherZone[0].Start = otherZone[0].Start.UTC()
	const title = "Made-up meeting"
	tests := []struct {
		name   string
		events []calendar.Event
		want   firstEventData
	}{
		{"minutes left", at(7, 3, 0), firstEventData{Hour: 7, Minute: 3, Title: title, Left: span{Minutes: 30}}},
		{"minutes rounded down", at(7, 2, 59), firstEventData{Hour: 7, Minute: 2, Title: title, Left: span{Minutes: 29}}},
		{"hours and minutes left", at(8, 0, 0), firstEventData{Hour: 8, Title: title, Left: span{Hours: 1, Minutes: 27}}},
		{"whole hour left", at(7, 33, 0), firstEventData{Hour: 7, Minute: 33, Title: title, Left: span{Hours: 1}}},
		{"far event", at(18, 0, 0), firstEventData{Hour: 18, Title: title, Left: span{Hours: 11, Minutes: 27}}},
		{"starts at the end of the sound", at(6, 33, 0), firstEventData{Hour: 6, Minute: 33, Title: title}},
		{"started 5 minutes ago", at(6, 28, 0), firstEventData{Hour: 6, Minute: 28, Title: title, Started: true, Ago: span{Minutes: 5}}},
		{"started minutes ago rounded down", at(6, 27, 30), firstEventData{Hour: 6, Minute: 27, Title: title, Started: true, Ago: span{Minutes: 5}}},
		{"started under a minute ago", at(6, 32, 30), firstEventData{Hour: 6, Minute: 32, Title: title, Started: true}},
		{"started over an hour ago", at(5, 31, 0), firstEventData{Hour: 5, Minute: 31, Title: title, Started: true, Ago: span{Hours: 1, Minutes: 2}}},
		{"start in another time zone", otherZone, firstEventData{Hour: 7, Minute: 3, Title: title, Left: span{Minutes: 30}}},
		{"first of several", append(at(7, 3, 0), later), firstEventData{Hour: 7, Minute: 3, Title: title, Left: span{Minutes: 30}}},
		{"no title", untitled, firstEventData{Hour: 7, Minute: 3, Left: span{Minutes: 30}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := newFirstEventData(tt.events[0], soundEnd); got != tt.want {
				t.Errorf("data = %+v, want %+v", got, tt.want)
			}

			speech := &fakeSpeech{audio: []byte("RIFF....WAVE")}
			b := &Briefer{Speech: speech}
			got, err := b.Prepare(context.Background(), 7, tt.events, soundEnd)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if speech.text != got.Text {
				t.Errorf("Synthesize text = %q, want %q", speech.text, got.Text)
			}
			golden := filepath.Join("testdata", "first_event", strings.ReplaceAll(tt.name, " ", "_")+".txt")
			if *update {
				if err := os.WriteFile(golden, []byte(got.Text+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("read golden file: %v", err)
			}
			if got.Text != strings.TrimSpace(string(want)) {
				t.Errorf("Text = %q, want %q from %s", got.Text, strings.TrimSpace(string(want)), golden)
			}
		})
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
