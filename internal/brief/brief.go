// Package brief prepares the briefing that follows the alarm sound: a
// Japanese text from a fixed template, and its speech.
//
// The Japanese text lives in the template files only, so that a change of
// the wording needs no change of the Go code.
package brief

import (
	"context"
	"embed"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/mkuri/press-start/internal/core/calendar"
)

//go:embed templates/*.tmpl
var templateFiles embed.FS

var templates = template.Must(template.New("").Option("missingkey=error").ParseFS(templateFiles, "templates/*.tmpl"))

// noEventTemplate is the text of a day without an event that counts.
const noEventTemplate = "no_event.tmpl"

// firstEventTemplate is the text of a day with a counted event.
const firstEventTemplate = "first_event.tmpl"

// firstEventData is the data of firstEventTemplate.
type firstEventData struct {
	// Hour and Minute are the start of the first event.
	Hour, Minute int
	// Title is the title of the first event.
	Title string
	// Started is true when the first event starts before the planned end
	// of the alarm sound.
	Started bool
	// Left is the time from the planned end of the alarm sound to the
	// start, when the event has not started.
	Left span
	// Ago is the time from the start to the planned end of the alarm
	// sound, when the event has started.
	Ago span
}

// span is a time in whole hours and minutes. A long time is easier to
// follow in hours and minutes than in minutes only.
type span struct {
	Hours, Minutes int
}

// newSpan returns d in whole minutes, rounded down, so that the briefing
// never promises more time than is left.
func newSpan(d time.Duration) span {
	m := int(d / time.Minute)
	return span{Hours: m / 60, Minutes: m % 60}
}

// Any is true when the span holds at least one minute.
func (s span) Any() bool { return s.Hours > 0 || s.Minutes > 0 }

// newFirstEventData returns the data of first, told at soundEnd. The start
// is in the location of soundEnd.
func newFirstEventData(first calendar.Event, soundEnd time.Time) firstEventData {
	start := first.Start.In(soundEnd.Location())
	d := firstEventData{Hour: start.Hour(), Minute: start.Minute(), Title: first.Title}
	if left := start.Sub(soundEnd); left >= 0 {
		d.Left = newSpan(left)
	} else {
		d.Started = true
		d.Ago = newSpan(-left)
	}
	return d
}

// Speech turns a Japanese text into audio. The speech adapter implements it.
type Speech interface {
	// Synthesize returns the audio of text, spoken with the voice styleID.
	Synthesize(ctx context.Context, text string, styleID int) ([]byte, error)
}

// Briefing is a prepared briefing.
type Briefing struct {
	// Text is the Japanese text of the briefing.
	Text string
	// Audio is the speech of Text, in the format of the Speech.
	Audio []byte
}

// Briefer prepares the briefing.
type Briefer struct {
	Speech Speech
}

// Prepare makes the briefing and its speech with the voice styleID. events
// are the counted events of the day, in the order of their start. soundEnd is
// the planned end of the alarm sound, in the time zone of the wake time.
//
// The briefing tells the start and the title of the first event, and the
// minutes from soundEnd to its start. Without events, it tells that the day
// has no event.
func (b *Briefer) Prepare(ctx context.Context, styleID int, events []calendar.Event, soundEnd time.Time) (Briefing, error) {
	name, data := noEventTemplate, any(nil)
	if len(events) > 0 {
		name, data = firstEventTemplate, newFirstEventData(events[0], soundEnd)
	}
	text, err := render(name, data)
	if err != nil {
		return Briefing{}, err
	}
	audio, err := b.Speech.Synthesize(ctx, text, styleID)
	if err != nil {
		// The error leaves out the text, because the text holds the
		// contents of an event.
		return Briefing{}, fmt.Errorf("synthesize the briefing: %w", err)
	}
	return Briefing{Text: text, Audio: audio}, nil
}

// render executes the template name. The line breaks around the text are
// only the form of the file, so they are removed.
func render(name string, data any) (string, error) {
	var sb strings.Builder
	if err := templates.ExecuteTemplate(&sb, name, data); err != nil {
		return "", fmt.Errorf("render the briefing: %w", err)
	}
	return strings.TrimSpace(sb.String()), nil
}
