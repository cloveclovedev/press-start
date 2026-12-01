package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	calendarapi "google.golang.org/api/calendar/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/mkuri/press-start/internal/core/calendar"
)

// mainCalendar is the ID that the Calendar API takes for the main calendar of
// the user.
const mainCalendar = "primary"

// CalendarSource reads events from Google Calendar. It is a calendar.Source.
//
// No error of a CalendarSource holds a calendar ID, the content of an event,
// or a secret value, because an error can leave the home server in a failure
// notification.
type CalendarSource struct {
	clientFile string
	tokenFile  string
	// endpoint replaces the address of the Calendar API in a test.
	endpoint string
	http     *http.Client

	mu sync.Mutex
	// access is the last access token. It stays in memory only.
	access *oauth2.Token
}

var _ calendar.Source = (*CalendarSource)(nil)

// NewCalendarSource returns a CalendarSource that uses the OAuth client JSON
// file at clientFile and the refresh token in the file at tokenFile. It reads
// the files when it needs a new access token, so a file that is missing or
// wrong is an error of Events, and a later read tries the file again.
func NewCalendarSource(clientFile, tokenFile string) *CalendarSource {
	return &CalendarSource{
		clientFile: clientFile,
		tokenFile:  tokenFile,
		http: &http.Client{
			// The API answers without a redirect. A redirect becomes an
			// error with its status code.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Events implements calendar.Source. When one calendar cannot be read, it
// returns an error and no events, so that the caller never takes a part of
// the events for all of them.
func (s *CalendarSource) Events(ctx context.Context, calendars []string, from, to time.Time) ([]calendar.Event, error) {
	if len(calendars) == 0 {
		calendars = []string{mainCalendar}
	}
	tok, err := s.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport:     &oauth2.Transport{Source: oauth2.StaticTokenSource(tok), Base: s.http.Transport},
		CheckRedirect: s.http.CheckRedirect,
	}
	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.endpoint))
	}
	svc, err := calendarapi.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("google: build the calendar client: %w", cause(ctx, err, tok.AccessToken))
	}

	events := []calendar.Event{}
	for i, id := range calendars {
		found, err := readCalendar(ctx, svc, id, from, to)
		if err != nil {
			var ae *googleapi.Error
			if errors.As(err, &ae) && ae.Code == http.StatusUnauthorized {
				// A revoked access token looks valid until it expires. The
				// next read must get a new one, which tells why.
				s.setAccess(nil)
			}
			// The position names the calendar without its ID.
			return nil, fmt.Errorf("google: read calendar %d of %d: %w", i+1, len(calendars), cause(ctx, err, id, tok.AccessToken))
		}
		events = append(events, found...)
	}
	return events, nil
}

// errStart does not quote the start, which is the content of an event.
var errStart = errors.New("an event has no valid start")

// readCalendar returns the events of one calendar that start from from until
// before to.
func readCalendar(ctx context.Context, svc *calendarapi.Service, id string, from, to time.Time) ([]calendar.Event, error) {
	var events []calendar.Event
	err := svc.Events.List(id).
		SingleEvents(true).
		OrderBy("startTime").
		// The API compares this bound with the end of an event and leaves
		// out an equal one. One second earlier keeps an event without a
		// length that starts exactly at from.
		TimeMin(from.Add(-time.Second).Format(time.RFC3339)).
		TimeMax(to.Format(time.RFC3339)).
		Pages(ctx, func(page *calendarapi.Events) error {
			for _, item := range page.Items {
				e, err := toEvent(item, from.Location())
				if err != nil {
					return err
				}
				// The API also returns an event that started before from
				// and is not over.
				if e.Start.Before(from) || !e.Start.Before(to) {
					continue
				}
				events = append(events, e)
			}
			return nil
		})
	return events, err
}

// toEvent maps an event of the API. An all-day event starts at the start of
// its day in loc.
func toEvent(item *calendarapi.Event, loc *time.Location) (calendar.Event, error) {
	if item == nil || item.Start == nil {
		return calendar.Event{}, errStart
	}
	e := calendar.Event{
		AllDay: item.Start.DateTime == "" && item.Start.Date != "",
		Declined: slices.ContainsFunc(item.Attendees, func(a *calendarapi.EventAttendee) bool {
			return a != nil && a.Self && a.ResponseStatus == "declined"
		}),
		Free: item.Transparency == "transparent",
	}
	var err error
	if e.AllDay {
		e.Start, err = time.ParseInLocation(time.DateOnly, item.Start.Date, loc)
	} else {
		e.Start, err = time.Parse(time.RFC3339, item.Start.DateTime)
	}
	if err != nil {
		return calendar.Event{}, errStart
	}
	return e, nil
}

// accessToken returns the last access token while it is valid, or gets a new
// one with the refresh token. The request for a new one ends with ctx, so
// that an endpoint that does not answer cannot hold up the caller.
func (s *CalendarSource) accessToken(ctx context.Context) (*oauth2.Token, error) {
	s.mu.Lock()
	tok := s.access
	s.mu.Unlock()
	if tok.Valid() {
		return tok, nil
	}

	cfg, err := loadConfig(s.clientFile)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	data, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("google: read refresh token: %w", err)
	}
	// A secret file can end with a newline.
	refresh := strings.TrimSpace(string(data))
	if refresh == "" {
		return nil, errors.New("google: read refresh token: the file is empty")
	}

	tok, err = cfg.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, s.http), &oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
			return nil, fmt.Errorf("google: get an access token: %w", calendar.ErrTokenExpired)
		}
		return nil, fmt.Errorf("google: get an access token: %w", cause(ctx, err, refresh, cfg.ClientSecret))
	}
	s.setAccess(tok)
	return tok, nil
}

func (s *CalendarSource) setAccess(tok *oauth2.Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = tok
}

// code is the shape of an error code of Google, such as "notFound" or
// "invalid_client". A text of another shape can hold a private value.
var code = regexp.MustCompile(`^[A-Za-z_]{1,64}$`)

// cause returns an error that tells why a request failed, without the values
// in private, the request URL, and the text of the answer. The result does
// not wrap err, because the text of err can hold them. It wraps only the
// error of ctx, so that a caller can match it.
func cause(ctx context.Context, err error, private ...string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var ae *googleapi.Error
	if errors.As(err, &ae) {
		var reasons []string
		for _, item := range ae.Errors {
			reasons = append(reasons, item.Reason)
		}
		return statusError(ae.Code, reasons, private)
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		return statusError(re.Response.StatusCode, []string{re.ErrorCode}, private)
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
		// The text of such an error can quote the answer.
		return errors.New("the answer is not the expected JSON")
	}
	var ue *url.Error
	for errors.As(err, &ue) {
		err = ue.Err
	}
	return errors.New(redact(err.Error(), private))
}

// statusError tells the status code of an answer, and those of reasons that
// have the shape of a code.
func statusError(status int, reasons, private []string) error {
	text := fmt.Sprintf("status %d", status)
	for _, r := range reasons {
		if code.MatchString(r) && !slices.Contains(private, r) {
			text += ", " + r
		}
	}
	return errors.New(text)
}

// redact replaces each of private in text, plain and URL-escaped.
func redact(text string, private []string) string {
	for _, p := range private {
		if p == "" || p == mainCalendar {
			continue
		}
		// The escaped forms go first. The plain form can be a part of them.
		for _, form := range []string{url.QueryEscape(p), url.PathEscape(p), p} {
			text = strings.ReplaceAll(text, form, "[redacted]")
		}
	}
	return text
}
