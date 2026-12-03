// Package voicevox turns a Japanese text into speech with a VOICEVOX engine.
//
// The engine runs on the home server with no route to the internet, so the
// speech needs no internet. The client makes two calls
// (https://github.com/VOICEVOX/voicevox_engine): POST /audio_query makes the
// query of the text, and POST /synthesis turns that query into a WAV file.
// No error of this package holds the text, because the text can hold the
// contents of the calendar.
package voicevox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// Client calls one VOICEVOX engine.
type Client struct {
	// BaseURL is the address of the engine, such as
	// "http://voicevox:50021".
	BaseURL string
	// HTTP sends the requests. A nil HTTP uses http.DefaultClient.
	HTTP *http.Client
}

func (c *Client) client() *http.Client {
	if c.HTTP == nil {
		return http.DefaultClient
	}
	return c.HTTP
}

// Synthesize returns the speech of text in the voice of styleID, as the
// bytes of a WAV file.
func (c *Client) Synthesize(ctx context.Context, text string, styleID int) ([]byte, error) {
	speaker := strconv.Itoa(styleID)
	query, err := c.post(ctx, "audio_query", url.Values{"speaker": {speaker}, "text": {text}}, nil)
	if err != nil {
		return nil, err
	}
	wav, err := c.post(ctx, "synthesis", url.Values{"speaker": {speaker}}, query)
	if err != nil {
		return nil, err
	}
	if !isWAV(wav) {
		return nil, errors.New("voicevox: synthesis: the answer is not a WAV file")
	}
	return wav, nil
}

// post sends a POST to the path step with the query values and the JSON
// body, and returns the body of the answer.
func (c *Client) post(ctx context.Context, step string, values url.Values, body []byte) ([]byte, error) {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: the base URL is not a URL", step)
	}
	u = u.JoinPath(step)
	u.RawQuery = values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: %w", step, cause(err))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: %w", step, cause(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("voicevox: %s: status %d", step, resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: %w", step, cause(err))
	}
	return data, nil
}

// cause removes the URL from err, because the URL of the audio query holds
// the text.
func cause(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// isWAV reports whether data starts with the header of a RIFF WAVE file.
func isWAV(data []byte) bool {
	return len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE"
}
