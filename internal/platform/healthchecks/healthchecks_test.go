package healthchecks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type request struct {
	method      string
	path        string
	query       string
	contentType string
	body        string
}

// fakeServer records the first request that the test has not read yet, and
// answers every request with status.
func fakeServer(t *testing.T, status int) (*httptest.Server, <-chan request) {
	t.Helper()
	got := make(chan request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case got <- request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), string(body)}:
		default:
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// The ping URL of a check ends with the key of the check.
const key = "/" + bareKey

// An error text can hold the key without the slash.
const bareKey = "0f7a1b2c-secret-key"

func newClient(t *testing.T, pingURL string) *Client {
	t.Helper()
	c, err := New(pingURL)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestSuccessSendsGetToThePingURL(t *testing.T) {
	srv, got := fakeServer(t, http.StatusOK)
	if err := newClient(t, srv.URL+key).Success(context.Background()); err != nil {
		t.Fatalf("Success: %v", err)
	}
	r := <-got
	if r.method != http.MethodGet || r.path != key {
		t.Errorf("request = %s %s, want GET %s", r.method, r.path, key)
	}
}

func TestFailSendsPostWithTheBody(t *testing.T) {
	srv, got := fakeServer(t, http.StatusOK)
	if err := newClient(t, srv.URL+key).Fail(context.Background(), "alarm did not ring"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	r := <-got
	if r.method != http.MethodPost || r.path != key+"/fail" {
		t.Errorf("request = %s %s, want POST %s/fail", r.method, r.path, key)
	}
	if !strings.HasPrefix(r.contentType, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", r.contentType)
	}
	if r.body != "alarm did not ring" {
		t.Errorf("body = %q, want %q", r.body, "alarm did not ring")
	}
}

func TestPingURLWithAQueryString(t *testing.T) {
	srv, got := fakeServer(t, http.StatusOK)
	c := newClient(t, srv.URL+key+"?create=1")
	for _, tt := range []struct {
		name string
		call func() error
		path string
	}{
		{"Success", func() error { return c.Success(context.Background()) }, key},
		{"Fail", func() error { return c.Fail(context.Background(), "x") }, key + "/fail"},
	} {
		if err := tt.call(); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if r := <-got; r.path != tt.path || r.query != "create=1" {
			t.Errorf("%s: request to %s?%s, want %s?create=1", tt.name, r.path, r.query, tt.path)
		}
	}
}

func TestNewRejectsAnInvalidURLWithoutItsText(t *testing.T) {
	for _, pingURL := range []string{
		"secret-key",
		"secret-key://hc-ping.com/x",
		"https:///secret-key",
		"https://:80/secret-key",
		"https://hc-ping.com",
		"https://hc-ping.com/",
		"https://hc-ping.com/.",
		"https://hc-ping.com/secret-key/..",
		"https://hc-ping.com/%2F",
		"https://hc-ping.com/%2F%2F",
		"https://hc-ping.com/%zzsecret-key",
		"https://hc-ping.com:secret-key/",
	} {
		_, err := New(pingURL)
		if err == nil {
			t.Errorf("New(%q): got nil error", pingURL)
			continue
		}
		if strings.Contains(err.Error(), "secret-key") || strings.Contains(err.Error(), "%zz") {
			t.Errorf("New(%q): error %q holds text of the URL", pingURL, err)
		}
	}
}

func TestNewTrimsWhiteSpace(t *testing.T) {
	c := newClient(t, " https://hc-ping.com"+key+" \n")
	if want := "https://hc-ping.com" + key; c.successURL != want {
		t.Errorf("success URL = %q, want %q", c.successURL, want)
	}
}

func TestBothURLsHaveTheSameCleanPath(t *testing.T) {
	c := newClient(t, "https://hc-ping.com//a//")
	if want := "https://hc-ping.com/a"; c.successURL != want || c.failURL != want+"/fail" {
		t.Errorf("URLs = %q and %q, want %q and %q", c.successURL, c.failURL, want, want+"/fail")
	}
}

func TestRedirectIsAnError(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		var followed atomic.Bool
		mux := http.NewServeMux()
		mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { followed.Store(true) })
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", status)
		})
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)

		c := newClient(t, srv.URL+key)
		if err := c.Success(context.Background()); err == nil {
			t.Errorf("Success: got nil error for status %d", status)
		}
		if err := c.Fail(context.Background(), "x"); err == nil {
			t.Errorf("Fail: got nil error for status %d", status)
		}
		if followed.Load() {
			t.Errorf("the client followed a redirect of status %d", status)
		}
	}
}

func TestServerErrorIsAnErrorWithoutTheURL(t *testing.T) {
	srv, _ := fakeServer(t, http.StatusServiceUnavailable)
	c := newClient(t, srv.URL+key)
	for name, call := range map[string]func() error{
		"Success": func() error { return c.Success(context.Background()) },
		"Fail":    func() error { return c.Fail(context.Background(), "x") },
	} {
		err := call()
		if err == nil {
			t.Fatalf("%s: got nil error for status 503", name)
		}
		if strings.Contains(err.Error(), bareKey) || strings.Contains(err.Error(), srv.URL) {
			t.Errorf("%s: error %q holds the ping URL", name, err)
		}
	}
}

func TestServerThatNeverAnswersTimesOut(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-stop
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })

	c := newClient(t, srv.URL+key)
	c.timeout = 50 * time.Millisecond
	for name, call := range map[string]func() error{
		"Success": func() error { return c.Success(context.Background()) },
		"Fail":    func() error { return c.Fail(context.Background(), "x") },
	} {
		start := time.Now()
		err := call()
		if err == nil {
			t.Fatalf("%s: got nil error from a server that never answers", name)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: returned after %v, want about the timeout", name, d)
		}
		if strings.Contains(err.Error(), bareKey) || strings.Contains(err.Error(), srv.URL) {
			t.Errorf("%s: error %q holds the ping URL", name, err)
		}
	}
}

func TestConnectionErrorKeepsItsCause(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	err := newClient(t, srv.URL+key).Success(context.Background())
	if err == nil {
		t.Fatal("got nil error from a closed server")
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("error %q does not hold the cause", err)
	}
	if strings.Contains(err.Error(), bareKey) || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("error %q holds the ping URL", err)
	}
}

func TestTLSErrorKeepsItsCause(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	// The client does not trust the certificate of the fake.
	err := newClient(t, srv.URL+key).Success(context.Background())
	if err == nil {
		t.Fatal("got nil error for a certificate that is not trusted")
	}
	if !strings.Contains(err.Error(), "certificate") {
		t.Errorf("error %q does not hold the cause", err)
	}
	if strings.Contains(err.Error(), bareKey) || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("error %q holds the ping URL", err)
	}
}

func TestBadLocationErrorHasNoKey(t *testing.T) {
	const pingKey, slug = "0f7a1b2c-secret-key", "my check"
	for _, location := range []string{
		"https://example.invalid/" + pingKey + "/my%20check/%zz",
		"https://example.invalid/" + pingKey + "/%zz",
		"https://example.invalid/other/my%20check/%zz",
		"https://example.invalid/?key=" + pingKey + "&slug=" + slug + "/%zz\x7f",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
		}))
		t.Cleanup(srv.Close)
		c := newClient(t, srv.URL+"/"+pingKey+"/my%20check")
		for name, call := range map[string]func() error{
			"Success": func() error { return c.Success(context.Background()) },
			"Fail":    func() error { return c.Fail(context.Background(), "x") },
		} {
			err := call()
			if err == nil {
				t.Fatalf("%s: got nil error for Location %q", name, location)
			}
			for _, text := range []string{pingKey, slug, "my%20check"} {
				if strings.Contains(err.Error(), text) {
					t.Errorf("%s: error %q holds %q", name, err, text)
				}
			}
		}
	}
}

func TestLongSegmentIsReplacedWhole(t *testing.T) {
	c := newClient(t, "https://hc-ping.com/abc/abcdef")
	if got, want := c.cause(errors.New("x abcdef y")).Error(), "x [redacted] y"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}

func TestLongCauseIsCutAfterTheReplacement(t *testing.T) {
	c := newClient(t, "https://hc-ping.com"+key)
	// The cut falls inside the key when it comes before the replacement.
	text := strings.Repeat("x", maxCause-5) + key + strings.Repeat("あ", maxCause)
	got := c.cause(errors.New(text)).Error()
	if len(got) > maxCause+len("...") {
		t.Errorf("error has %d bytes, want at most %d", len(got), maxCause+len("..."))
	}
	if strings.Contains(got, key[:4]) {
		t.Errorf("error %q holds a part of the key", got)
	}
	got = c.cause(errors.New("x" + strings.Repeat("あ", maxCause))).Error()
	if !utf8.ValidString(got) {
		t.Errorf("error %q is not valid UTF-8", got)
	}
}

func TestContextErrorsStay(t *testing.T) {
	srv, _ := fakeServer(t, http.StatusOK)
	c := newClient(t, srv.URL+key)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Success(canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	c.timeout = -time.Second
	if err := c.Success(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}

	// The errors of the context also stay inside another error.
	err := c.cause(&url.Error{Op: "Get", URL: srv.URL + key, Err: fmt.Errorf("lookup of %s: %w", key, context.Canceled)})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), bareKey) {
		t.Errorf("error = %v, want context.Canceled without the key", err)
	}
}
