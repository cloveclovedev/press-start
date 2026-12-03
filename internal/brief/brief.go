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
)

//go:embed templates/*.tmpl
var templateFiles embed.FS

var templates = template.Must(template.New("").Option("missingkey=error").ParseFS(templateFiles, "templates/*.tmpl"))

// noEventTemplate is the text of a day without an event that counts.
const noEventTemplate = "no_event.tmpl"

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

// Prepare makes the briefing of a day without an event that counts, and its
// speech with the voice styleID.
func (b *Briefer) Prepare(ctx context.Context, styleID int) (Briefing, error) {
	text, err := render(noEventTemplate, nil)
	if err != nil {
		return Briefing{}, err
	}
	audio, err := b.Speech.Synthesize(ctx, text, styleID)
	if err != nil {
		// The error leaves out the text, because a later text holds the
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
