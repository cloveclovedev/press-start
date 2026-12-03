// Package voicevox turns a Japanese text into speech with a VOICEVOX engine.
//
// The engine runs on the home server with no route to the internet, so the
// speech needs no internet. The client makes two calls
// (https://github.com/VOICEVOX/voicevox_engine): POST /audio_query makes the
// query of the text, and POST /synthesis turns that query into a WAV file.
// No error of this package holds the text, because the text can hold the
// contents of the calendar. No error holds a network address either, because
// the errors can go to the monitor outside the home server.
package voicevox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Timeout is the longest time that one call waits when the Client has no
// HTTP client of its own. An engine that does not answer must not hold up
// the briefing.
const Timeout = time.Minute

// The largest answers that the client reads. The query of a briefing is a
// few kilobytes, and one minute of speech at 24000 Hz is about 3 MB.
const (
	maxQuerySize = 4 << 20
	maxWAVSize   = 32 << 20
)

// defaultClient is the HTTP client of a Client with a nil HTTP.
var defaultClient = &http.Client{
	Timeout: Timeout,
	// A redirect would send the query, and so the text, to another host.
	// The client returns the 3xx answer itself, and that answer is an error.
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Client calls one VOICEVOX engine.
type Client struct {
	// BaseURL is the address of the engine, such as
	// "http://voicevox:50021".
	BaseURL string
	// HTTP sends the requests. A nil HTTP uses a client that waits at most
	// Timeout for one call and follows no redirect.
	HTTP *http.Client
}

func (c *Client) client() *http.Client {
	if c.HTTP == nil {
		return defaultClient
	}
	return c.HTTP
}

// Synthesize returns the speech of text in the voice of styleID, as the
// bytes of a WAV file.
func (c *Client) Synthesize(ctx context.Context, text string, styleID int) ([]byte, error) {
	speaker := strconv.Itoa(styleID)
	query, err := c.post(ctx, "audio_query", url.Values{"speaker": {speaker}, "text": {text}}, nil, maxQuerySize)
	if err != nil {
		return nil, err
	}
	wav, err := c.post(ctx, "synthesis", url.Values{"speaker": {speaker}}, query, maxWAVSize)
	if err != nil {
		return nil, err
	}
	if !isWAV(wav) {
		return nil, errors.New("voicevox: synthesis: the answer is not a WAV file")
	}
	return wav, nil
}

// post sends a POST to the path step with the query values and the JSON
// body, and returns the body of the answer, of at most limit bytes.
func (c *Client) post(ctx context.Context, step string, values url.Values, body []byte, limit int64) ([]byte, error) {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: the base URL is not a URL", step)
	}
	u = u.JoinPath(step)
	u.RawQuery = values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: %w", step, cause(ctx, err))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: %w", step, cause(ctx, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("voicevox: %s: status %d", step, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("voicevox: %s: %w", step, cause(ctx, err))
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("voicevox: %s: the answer is larger than %d bytes", step, limit)
	}
	return data, nil
}

// cause returns the reason of err with no URL and no network address. The
// URL of the audio query holds the text.
func cause(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ue *url.Error
	for errors.As(err, &ue) {
		err = ue.Err
	}
	// The whole text of a DNS error can hold the resolver and the local
	// address, also in the reason.
	var de *net.DNSError
	if errors.As(err, &de) {
		switch {
		case de.IsNotFound:
			return errors.New("DNS lookup: no such host")
		case de.IsTimeout:
			return errors.New("DNS lookup: timeout")
		}
		return errors.New("DNS lookup failed")
	}
	// The text of a network error holds the local and the remote address.
	var oe *net.OpError
	for errors.As(err, &oe) {
		err = oe.Err
	}
	return err
}

// isWAV reports whether data starts with the header of a RIFF WAVE file.
func isWAV(data []byte) bool {
	return len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE"
}
