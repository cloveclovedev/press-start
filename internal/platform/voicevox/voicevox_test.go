package voicevox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeWAV is the header of an empty WAV file.
var fakeWAV = append([]byte("RIFF\x24\x00\x00\x00WAVE"), make([]byte, 32)...)

const fakeQuery = `{"accent_phrases":[],"speedScale":1.0,"outputSamplingRate":24000}`

type call struct {
	method      string
	path        string
	query       map[string][]string
	contentType string
	body        string
}

// fakeEngine records the calls and answers them as the handlers say.
type fakeEngine struct {
	mu    sync.Mutex
	calls []call

	queryStatus int
	synthStatus int
	synthBody   []byte
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{queryStatus: http.StatusOK, synthStatus: http.StatusOK, synthBody: fakeWAV}
}

func (e *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	e.calls = append(e.calls, call{r.Method, r.URL.Path, r.URL.Query(), r.Header.Get("Content-Type"), string(body)})
	e.mu.Unlock()
	switch r.URL.Path {
	case "/audio_query":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(e.queryStatus)
		io.WriteString(w, fakeQuery)
	case "/synthesis":
		w.Header().Set("Content-Type", "audio/wav")
		w.WriteHeader(e.synthStatus)
		w.Write(e.synthBody)
	default:
		http.NotFound(w, r)
	}
}

func TestSynthesize(t *testing.T) {
	e := newFakeEngine()
	srv := httptest.NewServer(e)
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}

	wav, err := c.Synthesize(context.Background(), "テストの文です。", 7)
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if !bytes.Equal(wav, fakeWAV) {
		t.Errorf("Synthesize = %q, want the WAV of the engine", wav)
	}
	if len(e.calls) != 2 {
		t.Fatalf("calls = %+v, want 2", e.calls)
	}
	q, s := e.calls[0], e.calls[1]
	if q.method != http.MethodPost || q.path != "/audio_query" ||
		q.query["speaker"][0] != "7" || q.query["text"][0] != "テストの文です。" {
		t.Errorf("first call = %+v, want POST /audio_query with speaker 7 and the text", q)
	}
	if s.method != http.MethodPost || s.path != "/synthesis" || s.query["speaker"][0] != "7" || len(s.query) != 1 {
		t.Errorf("second call = %+v, want POST /synthesis with speaker 7 only", s)
	}
	if s.body != fakeQuery || s.contentType != "application/json" {
		t.Errorf("synthesis body = %q (%s), want the query unchanged as JSON", s.body, s.contentType)
	}
}

func TestSynthesizeBaseURLWithSlash(t *testing.T) {
	e := newFakeEngine()
	srv := httptest.NewServer(e)
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/", HTTP: srv.Client()}
	if _, err := c.Synthesize(context.Background(), "テスト", 1); err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if e.calls[0].path != "/audio_query" || e.calls[1].path != "/synthesis" {
		t.Errorf("paths = %s %s, want /audio_query /synthesis", e.calls[0].path, e.calls[1].path)
	}
}

func TestSynthesizeErrors(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*fakeEngine)
		want  string
		calls int
	}{
		{"query status", func(e *fakeEngine) { e.queryStatus = http.StatusUnprocessableEntity }, "voicevox: audio_query: status 422", 1},
		{"synthesis status", func(e *fakeEngine) { e.synthStatus = http.StatusInternalServerError }, "voicevox: synthesis: status 500", 2},
		{"not a WAV", func(e *fakeEngine) { e.synthBody = []byte(`{"detail":"made-up error"}`) }, "voicevox: synthesis: the answer is not a WAV file", 2},
		{"short body", func(e *fakeEngine) { e.synthBody = []byte("RIFF") }, "voicevox: synthesis: the answer is not a WAV file", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newFakeEngine()
			tt.setup(e)
			srv := httptest.NewServer(e)
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
			wav, err := c.Synthesize(context.Background(), "秘密の予定", 1)
			if err == nil || err.Error() != tt.want {
				t.Errorf("Synthesize error = %v, want %q", err, tt.want)
			}
			if wav != nil {
				t.Errorf("Synthesize = %q, want nil", wav)
			}
			if len(e.calls) != tt.calls {
				t.Errorf("calls = %d, want %d", len(e.calls), tt.calls)
			}
		})
	}
}

func TestSynthesizeCanceled(t *testing.T) {
	e := newFakeEngine()
	srv := httptest.NewServer(e)
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Synthesize(ctx, "秘密の予定", 1)
	if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "voicevox: audio_query: ") {
		t.Errorf("Synthesize error = %v, want the cancel of ctx at audio_query", err)
	}
	if len(e.calls) != 0 {
		t.Errorf("calls = %d, want 0", len(e.calls))
	}
}

func TestSynthesizeCanceledDuringSynthesis(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The server can miss the closed connection while the body of the
	// request is unread, so the handler also ends when the test ends.
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/audio_query" {
			io.WriteString(w, fakeQuery)
			return
		}
		cancel()
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	defer srv.Close()
	defer close(done)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	_, err := c.Synthesize(ctx, "秘密の予定", 1)
	if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "voicevox: synthesis: ") {
		t.Errorf("Synthesize error = %v, want the cancel of ctx at synthesis", err)
	}
}

func TestSynthesizeErrorHoldsNoText(t *testing.T) {
	// No server listens on this address, so the request fails with a
	// url.Error, whose text holds the URL.
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	c := &Client{BaseURL: srv.URL}
	_, err := c.Synthesize(context.Background(), "secret-title", 1)
	if err == nil {
		t.Fatal("Synthesize = nil error, want an error")
	}
	if strings.Contains(err.Error(), "secret-title") || !strings.HasPrefix(err.Error(), "voicevox: audio_query: ") {
		t.Errorf("Synthesize error = %v, want the step and no text", err)
	}
}
