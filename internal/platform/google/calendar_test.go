package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mkuri/press-start/internal/core/calendar"
)

var (
	jst  = time.FixedZone("JST", 9*60*60)
	from = time.Date(2030, 1, 10, 0, 0, 0, 0, jst)
	to   = time.Date(2030, 1, 12, 0, 0, 0, 0, jst)
)

// testID is a calendar ID whose escaped forms differ from the plain form.
const testID = "team one/#x@group.example"

// fakeGoogle is a token endpoint and a Calendar API.
type fakeGoogle struct {
	*httptest.Server
	source *CalendarSource
	// tokenCalls counts the requests to the token endpoint.
	tokenCalls int
	// listed holds the calendar ID of each request to the Calendar API.
	listed []string
	// queries holds the query of each request to the Calendar API.
	queries []url.Values
}

// newFakeGoogle starts a fake. A nil token answers with an access token.
// list answers a request for the events of the calendar id.
func newFakeGoogle(t *testing.T, token http.HandlerFunc, list func(w http.ResponseWriter, r *http.Request, id string)) *fakeGoogle {
	t.Helper()
	f := &fakeGoogle{}
	if token == nil {
		token = func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
			}
			if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != "the-refresh-token" {
				t.Errorf("grant_type = %q, or the refresh token is wrong", r.PostForm.Get("grant_type"))
			}
			answer(w, http.StatusOK, `{"access_token":"the-access-token","token_type":"Bearer","expires_in":3600}`)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.tokenCalls++
		token(w, r)
	})
	mux.HandleFunc("GET /calendars/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer the-access-token" {
			t.Errorf("Authorization = %q", got)
		}
		f.listed = append(f.listed, r.PathValue("id"))
		f.queries = append(f.queries, r.URL.Query())
		list(w, r, r.PathValue("id"))
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "client.json"), clientJSON(f.URL+"/token"))
	writeFile(t, filepath.Join(dir, "token"), "the-refresh-token\n")
	f.source = NewCalendarSource(filepath.Join(dir, "client.json"), filepath.Join(dir, "token"))
	f.source.endpoint = f.URL + "/"
	return f
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func answer(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

// answerItems answers with a page that holds the given JSON events.
func answerItems(w http.ResponseWriter, items ...string) {
	answer(w, http.StatusOK, `{"items":[`+strings.Join(items, ",")+`]}`)
}

func timed(start string) string {
	return `{"start":{"dateTime":"` + start + `"}}`
}

// wantNoPrivateText fails the test when the text of err holds a calendar ID,
// the content of an event, or a secret value.
func wantNoPrivateText(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil")
	}
	for _, private := range []string{
		testID, url.PathEscape(testID), url.QueryEscape(testID), "group.example", "the-title", "98765432109876543210",
		"the-refresh-token", "the-access-token", "http://",
	} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("error %q holds %q", err, private)
		}
	}
}

func TestCalendarSourceReadsEachListedCalendar(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) {
		if id == "a@example" {
			answerItems(w, timed("2030-01-10T09:00:00+09:00"))
			return
		}
		answerItems(w, timed("2030-01-10T10:00:00+09:00"))
	})
	events, err := f.source.Events(context.Background(), []string{"a@example", testID}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a@example", testID}; !slices.Equal(f.listed, want) {
		t.Errorf("calendars = %q, want %q", f.listed, want)
	}
	if len(events) != 2 || !events[0].Start.Equal(from.Add(9*time.Hour)) || !events[1].Start.Equal(from.Add(10*time.Hour)) {
		t.Errorf("events = %v", events)
	}
	for _, q := range f.queries {
		if q.Get("singleEvents") != "true" || q.Get("orderBy") != "startTime" {
			t.Errorf("query = %v", q)
		}
		if q.Get("timeMin") != "2030-01-09T23:59:59+09:00" || q.Get("timeMax") != "2030-01-12T00:00:00+09:00" {
			t.Errorf("timeMin = %q, timeMax = %q", q.Get("timeMin"), q.Get("timeMax"))
		}
	}
}

func TestCalendarSourceReadsTheMainCalendarWithoutAList(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) { answerItems(w) })
	if _, err := f.source.Events(context.Background(), nil, from, to); err != nil {
		t.Fatal(err)
	}
	if want := []string{"primary"}; !slices.Equal(f.listed, want) {
		t.Errorf("calendars = %q, want %q", f.listed, want)
	}
}

func TestCalendarSourceMarksEvents(t *testing.T) {
	const start = `"start":{"dateTime":"2030-01-10T09:00:00+09:00"}`
	nine := from.Add(9 * time.Hour)
	for name, tc := range map[string]struct {
		item string
		want calendar.Event
	}{
		"plain":             {`{` + start + `}`, calendar.Event{Start: nine}},
		"other time zone":   {`{"start":{"dateTime":"2030-01-10T00:00:00Z"}}`, calendar.Event{Start: nine}},
		"all-day":           {`{"start":{"date":"2030-01-10"}}`, calendar.Event{Start: from, AllDay: true}},
		"free":              {`{` + start + `,"transparency":"transparent"}`, calendar.Event{Start: nine, Free: true}},
		"opaque":            {`{` + start + `,"transparency":"opaque"}`, calendar.Event{Start: nine}},
		"declined":          {`{` + start + `,"attendees":[{"responseStatus":"accepted"},{"self":true,"responseStatus":"declined"}]}`, calendar.Event{Start: nine, Declined: true}},
		"accepted":          {`{` + start + `,"attendees":[{"self":true,"responseStatus":"accepted"}]}`, calendar.Event{Start: nine}},
		"declined by other": {`{` + start + `,"attendees":[{"responseStatus":"declined"},{"self":true,"responseStatus":"accepted"}]}`, calendar.Event{Start: nine}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) { answerItems(w, tc.item) })
			events, err := f.source.Events(context.Background(), nil, from, to)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 {
				t.Fatalf("events = %v", events)
			}
			got := events[0]
			if !got.Start.Equal(tc.want.Start) {
				t.Errorf("Start = %v, want %v", got.Start, tc.want.Start)
			}
			got.Start = tc.want.Start
			if got != tc.want {
				t.Errorf("event = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCalendarSourceReadsEachPage(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) {
		if r.URL.Query().Get("pageToken") == "" {
			answer(w, http.StatusOK, `{"items":[`+timed("2030-01-10T09:00:00+09:00")+`],"nextPageToken":"two"}`)
			return
		}
		answerItems(w, timed("2030-01-11T09:00:00+09:00"))
	})
	events, err := f.source.Events(context.Background(), nil, from, to)
	if err != nil || len(events) != 2 {
		t.Errorf("events = %v, err = %v", events, err)
	}
}

func TestCalendarSourceKeepsOnlyEventsThatStartInTheRange(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) {
		answerItems(w,
			timed("2030-01-09T23:59:59+09:00"),
			timed("2030-01-10T00:00:00+09:00"),
			timed("2030-01-11T23:59:59+09:00"),
			timed("2030-01-12T00:00:00+09:00"),
		)
	})
	events, err := f.source.Events(context.Background(), nil, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || !events[0].Start.Equal(from) || !events[1].Start.Equal(to.Add(-time.Second)) {
		t.Errorf("events = %v", events)
	}
}

func TestCalendarSourceUsesTheAccessTokenAgain(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) { answerItems(w) })
	for range 2 {
		if _, err := f.source.Events(context.Background(), nil, from, to); err != nil {
			t.Fatal(err)
		}
	}
	if f.tokenCalls != 1 {
		t.Errorf("token requests = %d, want 1", f.tokenCalls)
	}
}

func TestCalendarSourceNeverWritesTheToken(t *testing.T) {
	f := newFakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, `{"access_token":"the-access-token","token_type":"Bearer","expires_in":3600,"refresh_token":"another"}`)
	}, func(w http.ResponseWriter, r *http.Request, id string) { answerItems(w) })
	if _, err := f.source.Events(context.Background(), nil, from, to); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.source.tokenFile)
	if err != nil || string(data) != "the-refresh-token\n" {
		t.Errorf("token file = %q, err = %v", data, err)
	}
	entries, err := os.ReadDir(filepath.Dir(f.source.tokenFile))
	if err != nil || len(entries) != 2 {
		t.Errorf("files = %v, err = %v", entries, err)
	}
}

func TestCalendarSourceTellsThatTheTokenEnded(t *testing.T) {
	f := newFakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusBadRequest, `{"error":"invalid_grant","error_description":"the-refresh-token"}`)
	}, nil)
	_, err := f.source.Events(context.Background(), []string{testID}, from, to)
	if !errors.Is(err, calendar.ErrTokenExpired) {
		t.Errorf("err = %v, want ErrTokenExpired", err)
	}
	wantNoPrivateText(t, err)
	if f.tokenCalls != 1 {
		t.Errorf("token requests = %d, want 1", f.tokenCalls)
	}
}

func TestCalendarSourceTokenFailuresThatAreNotTheEndOfTheToken(t *testing.T) {
	for name, tc := range map[string]struct {
		token http.HandlerFunc
		want  string
	}{
		"code": {func(w http.ResponseWriter, r *http.Request) {
			answer(w, http.StatusUnauthorized, `{"error":"invalid_client","error_description":"the-refresh-token"}`)
		}, "status 401, invalid_client"},
		"no JSON": {func(w http.ResponseWriter, r *http.Request) {
			answer(w, http.StatusServiceUnavailable, "the-refresh-token")
		}, "status 503"},
		"broken JSON": {func(w http.ResponseWriter, r *http.Request) {
			answer(w, http.StatusOK, "the-access-token")
		}, "oauth2: cannot parse json"},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}, "status 302"},
		"closed": {func(w http.ResponseWriter, r *http.Request) {
			panic(http.ErrAbortHandler)
		}, "EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGoogle(t, tc.token, nil)
			_, err := f.source.Events(context.Background(), []string{testID}, from, to)
			wantNoPrivateText(t, err)
			if errors.Is(err, calendar.ErrTokenExpired) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCalendarSourceGetsANewAccessTokenAfterA401(t *testing.T) {
	ended := false
	f := newFakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		if ended {
			answer(w, http.StatusBadRequest, `{"error":"invalid_grant"}`)
			return
		}
		answer(w, http.StatusOK, `{"access_token":"the-access-token","token_type":"Bearer","expires_in":3600}`)
	}, func(w http.ResponseWriter, r *http.Request, id string) {
		answer(w, http.StatusUnauthorized, `{"error":{"code":401,"errors":[{"reason":"authError"}]}}`)
	})
	_, err := f.source.Events(context.Background(), nil, from, to)
	if err == nil || errors.Is(err, calendar.ErrTokenExpired) {
		t.Errorf("first read: err = %v", err)
	}
	ended = true
	if _, err := f.source.Events(context.Background(), nil, from, to); !errors.Is(err, calendar.ErrTokenExpired) {
		t.Errorf("second read: err = %v, want ErrTokenExpired", err)
	}
}

func TestCalendarSourceRequestFailureHoldsNoCalendarID(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) { answerItems(w) })
	// The read before gives the access token, so that the Calendar API
	// itself cannot be reached after the close.
	if _, err := f.source.Events(context.Background(), []string{testID}, from, to); err != nil {
		t.Fatal(err)
	}
	f.Close()
	_, err := f.source.Events(context.Background(), []string{"a@example", testID}, from, to)
	wantNoPrivateText(t, err)
	if !strings.Contains(err.Error(), "read calendar 1 of 2") || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("err = %v, want the position and the cause", err)
	}
	if strings.Contains(err.Error(), "a@example") {
		t.Errorf("error %q holds the calendar ID", err)
	}
}

func TestCalendarSourceAPIErrorKeepsStatusAndReason(t *testing.T) {
	// The message repeats what the request holds, as a server may do.
	text, err := json.Marshal(testID + " " + url.PathEscape(testID) + " " + url.QueryEscape(testID) + " the-access-token the-title")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"403":                    {http.StatusForbidden, `{"error":{"code":403,"message":` + string(text) + `,"errors":[{"reason":"forbidden","message":` + string(text) + `}]}}`, "status 403, forbidden"},
		"404":                    {http.StatusNotFound, `{"error":{"code":404,"message":` + string(text) + `,"errors":[{"reason":"notFound","message":` + string(text) + `}]}}`, "status 404, notFound"},
		"reason that is no code": {http.StatusForbidden, `{"error":{"code":403,"errors":[{"reason":` + string(text) + `}]}}`, "status 403"},
		"no JSON":                {http.StatusBadGateway, string(text), "status 502"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) { answer(w, tc.status, tc.body) })
			events, err := f.source.Events(context.Background(), []string{testID}, from, to)
			wantNoPrivateText(t, err)
			if want := "google: read calendar 1 of 1: " + tc.want; err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
			if events != nil {
				t.Errorf("events = %v", events)
			}
		})
	}
}

func TestCalendarSourceOneFailureFailsTheRead(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) {
		if id == testID {
			answer(w, http.StatusNotFound, `{}`)
			return
		}
		answerItems(w, timed("2030-01-10T09:00:00+09:00"))
	})
	events, err := f.source.Events(context.Background(), []string{"a@example", testID}, from, to)
	wantNoPrivateText(t, err)
	if events != nil || !strings.Contains(err.Error(), "read calendar 2 of 2") {
		t.Errorf("events = %v, err = %v", events, err)
	}
}

func TestCalendarSourceBrokenAnswerHoldsNoContent(t *testing.T) {
	for name, body := range map[string]string{
		"no start":     `{"items":[{"summary":"the-title"}]}`,
		"broken start": `{"items":[{"summary":"the-title","start":{"dateTime":"the-title"}}]}`,
		"wrong type":   `{"items":[{"summary":"the-title","start":"the-title"}]}`,
		"large number": `{"items":[{"sequence":98765432109876543210}]}`,
		"no JSON":      `the-title`,
		"cut off":      `{"items":[{"summary":"the-title`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) { answer(w, http.StatusOK, body) })
			_, err := f.source.Events(context.Background(), []string{testID}, from, to)
			wantNoPrivateText(t, err)
		})
	}
}

func TestCalendarSourceRedactsARepeatedCalendarID(t *testing.T) {
	// The text of this failure quotes the header of the answer.
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) {
		w.Header().Set("Location", "http://[/"+url.PathEscape(id)+"/"+url.QueryEscape(id)+"/the-access-token")
		w.WriteHeader(http.StatusFound)
	})
	_, err := f.source.Events(context.Background(), []string{testID}, from, to)
	if err == nil {
		t.Fatal("err = nil")
	}
	for _, private := range []string{testID, url.PathEscape(testID), url.QueryEscape(testID), "the-access-token"} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("error %q holds %q", err, private)
		}
	}
}

func TestCalendarSourceTriesTheFilesAgain(t *testing.T) {
	f := newFakeGoogle(t, nil, func(w http.ResponseWriter, r *http.Request, id string) { answerItems(w) })
	client, err := os.ReadFile(f.source.clientFile)
	if err != nil {
		t.Fatal(err)
	}
	fails := func(when string) {
		t.Helper()
		if _, err := f.source.Events(context.Background(), nil, from, to); err == nil {
			t.Errorf("%s: err = nil", when)
		}
	}
	os.Remove(f.source.clientFile)
	fails("no client file")
	writeFile(t, f.source.clientFile, "client")
	fails("broken client file")
	writeFile(t, f.source.clientFile, string(client))
	os.Remove(f.source.tokenFile)
	fails("no token file")
	writeFile(t, f.source.tokenFile, "\n")
	fails("empty token file")
	if f.tokenCalls != 0 {
		t.Errorf("token requests = %d, want 0", f.tokenCalls)
	}
	writeFile(t, f.source.tokenFile, "the-refresh-token")
	if _, err := f.source.Events(context.Background(), nil, from, to); err != nil {
		t.Error(err)
	}
}

func TestCalendarSourceStopsWithTheContext(t *testing.T) {
	// Closing done lets the handler end, so that the server can close.
	hang := func(done chan struct{}) { <-done }
	for name, build := range map[string]func(done chan struct{}) *fakeGoogle{
		"token endpoint": func(done chan struct{}) *fakeGoogle {
			return newFakeGoogle(t, func(http.ResponseWriter, *http.Request) { hang(done) }, nil)
		},
		"calendar API": func(done chan struct{}) *fakeGoogle {
			return newFakeGoogle(t, nil, func(http.ResponseWriter, *http.Request, string) { hang(done) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan struct{})
			defer close(done)
			f := build(done)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			_, err := f.source.Events(ctx, []string{testID}, from, to)
			wantNoPrivateText(t, err)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want DeadlineExceeded", err)
			}
		})
	}
}
