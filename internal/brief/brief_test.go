package brief

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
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

	got, err := b.Prepare(context.Background(), 7)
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

	got, err := b.Prepare(context.Background(), 0)
	if !errors.Is(err, speechErr) {
		t.Fatalf("Prepare error = %v, want %v", err, speechErr)
	}
	if strings.Contains(err.Error(), noEventText(t)) {
		t.Errorf("error %q holds the text of the briefing", err)
	}
	if got.Text != "" || got.Audio != nil {
		t.Errorf("Briefing = %+v, want empty", got)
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
