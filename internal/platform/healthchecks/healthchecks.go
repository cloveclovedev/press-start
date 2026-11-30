// Package healthchecks reports to Healthchecks.io that the service runs, or
// that it fails.
//
// The client uses the Pinging API (https://healthchecks.io/docs/http_api/):
// a GET to the ping URL is a success, and a POST to the ping URL with the
// suffix "/fail" is a failure. The ping URL holds the key of the check, so
// no error of this package holds the URL.
package healthchecks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Timeout is the longest time that one request waits. A monitor that does
// not answer must not hold up the service.
const Timeout = 10 * time.Second

// Client sends pings to one check.
type Client struct {
	successURL string
	failURL    string
	timeout    time.Duration
	http       *http.Client
}

// New returns a Client for the check of pingURL, such as
// "https://hc-ping.com/<uuid>". It returns an error when pingURL is not an
// absolute HTTP URL.
func New(pingURL string) (*Client, error) {
	u, err := url.Parse(pingURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		// The text of a parse error quotes parts of the URL.
		return nil, errors.New("healthchecks: the ping URL is not an absolute HTTP URL")
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = strings.TrimSuffix(u.RawPath, "/")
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
		return fmt.Errorf("healthchecks: %s: %w", name, withoutURL(err))
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("healthchecks: %s: %w", name, withoutURL(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("healthchecks: %s: status %d", name, resp.StatusCode)
	}
	return nil
}

// withoutURL returns the cause of a network error, because the text of a
// *url.Error holds the URL, and the text of a *net.OpError or a *net.DNSError
// holds the address or the name of the host.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		err = oe.Err
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		err = errors.New(de.Err)
	}
	return err
}
