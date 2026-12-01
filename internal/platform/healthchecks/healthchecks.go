// Package healthchecks reports to Healthchecks.io that the service runs, or
// that it fails.
//
// The client uses the Pinging API (https://healthchecks.io/docs/http_api/):
// a GET to the ping URL is a success, and a POST to the ping URL with the
// suffix "/fail" is a failure. The path of the ping URL holds the key of
// the check, so no error of this package holds the key. The package finds the
// key as the ping URL spells it, plain or percent-encoded. It does not find a
// key that a broken answer spells in another way.
package healthchecks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Timeout is the longest time that one request waits. A monitor that does
// not answer must not hold up the service.
const Timeout = 10 * time.Second

var errPingURL = errors.New("healthchecks: the ping URL is not an absolute HTTP URL with a path")

// Client sends pings to one check.
type Client struct {
	successURL string
	failURL    string
	timeout    time.Duration
	http       *http.Client
	// redact replaces the key in a text.
	redact *strings.Replacer
}

// New returns a Client for the check of pingURL, such as
// "https://hc-ping.com/<uuid>". White space around pingURL does not count, because
// a secret file can end with a newline. New returns an error when pingURL is
// not an absolute HTTP URL with a path.
func New(pingURL string) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(pingURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		// The text of a parse error quotes parts of the URL.
		return nil, errPingURL
	}
	// JoinPath cleans the path, so that both URLs have the same base.
	u = u.JoinPath()
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = strings.TrimSuffix(u.RawPath, "/")
	if strings.Trim(u.Path, "/") == "" {
		return nil, errPingURL
	}
	return &Client{
		successURL: u.String(),
		// A query string stays after the path.
		failURL: u.JoinPath("fail").String(),
		timeout: Timeout,
		http: &http.Client{
			// A redirect does not reach the check, so it must not become a
			// success. The client returns the 3xx answer itself.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		redact: redactor(u),
	}, nil
}

// Success tells Healthchecks.io that the service runs.
func (c *Client) Success(ctx context.Context) error {
	return c.send(ctx, "success", http.MethodGet, c.successURL, "")
}

// Fail tells Healthchecks.io that the service fails. Body is the text that
// the check shows with the failure.
func (c *Client) Fail(ctx context.Context, body string) error {
	return c.send(ctx, "fail", http.MethodPost, c.failURL, body)
}

func (c *Client) send(ctx context.Context, name, method, target, body string) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("healthchecks: %s: %w", name, c.cause(err))
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("healthchecks: %s: %w", name, c.cause(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("healthchecks: %s: status %d", name, resp.StatusCode)
	}
	return nil
}

// redactor replaces the path of u, and each segment of the path, because a
// server or an error can repeat only a part of the path.
func redactor(u *url.URL) *strings.Replacer {
	var secrets []string
	for _, path := range []string{u.EscapedPath(), u.Path} {
		secrets = append(secrets, path)
		for _, segment := range strings.Split(path, "/") {
			if segment != "" {
				secrets = append(secrets, segment)
			}
		}
	}
	// The replacer takes the first match in this order, so a text must come
	// before its own prefix.
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, s := range secrets {
		pairs = append(pairs, s, "[redacted]")
	}
	return strings.NewReplacer(pairs...)
}

// maxCause is the longest text of a cause, in bytes. A cause can quote a
// header of the answer, which can be long.
const maxCause = 500

// cause returns the cause of err with the key replaced in its text. The
// result does not wrap err, because the text of err can hold the key. It
// wraps only the error of the context, so that a caller can match it.
func (c *Client) cause(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	text := c.redact.Replace(err.Error())
	// The cut comes after the replacement, so that it leaves no part of the key.
	if len(text) > maxCause {
		text = strings.ToValidUTF8(text[:maxCause], "") + "..."
	}
	for _, ctxErr := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, ctxErr) {
			return &contextError{text: text, err: ctxErr}
		}
	}
	return errors.New(text)
}

// contextError is an error of the context with the text of the whole cause.
type contextError struct {
	text string
	err  error
}

func (e *contextError) Error() string { return e.text }
func (e *contextError) Unwrap() error { return e.err }
