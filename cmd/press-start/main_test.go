package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mkuri/press-start/internal/alarm"
	"github.com/mkuri/press-start/internal/brief"
	"github.com/mkuri/press-start/internal/core/calendar"
	"github.com/mkuri/press-start/internal/platform/healthchecks"
)

// syncBuffer is a bytes.Buffer that the test reads while run writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fakePlayer plays nothing.
type fakePlayer struct{}

func (fakePlayer) SetVolume(context.Context, int) error              { return nil }
func (fakePlayer) Play(context.Context, string, time.Duration) error { return nil }
func (fakePlayer) PlayOnce(context.Context, io.Reader) error         { return nil }

func newFakePlayer(config) alarm.Player { return fakePlayer{} }

// fakeSource returns the events that events makes from the start of the
// period that the poller asks for.
type fakeSource struct {
	events func(from time.Time) []calendar.Event
}

func (s fakeSource) Events(_ context.Context, _ []string, from, _ time.Time) ([]calendar.Event, error) {
	return s.events(from), nil
}

// noEvents is a source of a calendar without events.
func noEvents(config) calendar.Source {
	return fakeSource{events: func(time.Time) []calendar.Event { return nil }}
}

// fastClock is the system clock with each wait 1000 times shorter, so that
// the scheduler decides again within a test.
type fastClock struct{ alarm.SystemClock }

func (fastClock) After(d time.Duration) <-chan time.Time { return time.After(d / 1000) }

// fakeSpeech returns a fixed audio at once.
type fakeSpeech struct{}

func (fakeSpeech) Synthesize(context.Context, string, int) ([]byte, error) {
	return []byte("RIFF....WAVE"), nil
}

func newFakeSpeech(config) brief.Speech { return fakeSpeech{} }

// fakeDeps plays nothing, reads a calendar without events, and calls no
// speech engine.
var fakeDeps = deps{clock: fastClock{}, newPlayer: newFakePlayer, newSource: noEvents, newSpeech: newFakeSpeech}

// writeSettings writes a valid settings file with the alarm setting 07:00 and
// its sound file, and returns the path of the settings file.
func writeSettings(t *testing.T) string {
	t.Helper()
	return writeSettingsAt(t, "07:00")
}

// writeSettingsAt writes a valid settings file with the alarm setting at
// alarmTime on each weekday, and its sound file. It returns the path of the
// settings file.
func writeSettingsAt(t *testing.T, alarmTime string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "alarm.mp3"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "settings.toml")
	data := "[alarm]\nsound_file = \"alarm.mp3\"\nvolume = 50\n\n[alarm.weekdays]\n"
	for _, day := range []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"} {
		data += day + " = \"" + alarmTime + "\"\n"
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func validEnv(settingsPath string) map[string]string {
	return map[string]string{
		envSettings:     settingsPath,
		envALSADevice:   "default",
		envMixerCard:    "0",
		envMixerControl: "Master",
		envTZ:           "Asia/Tokyo",
		// The fake sources of the tests do not read the files.
		envGoogleClientFile: "client.json",
		envGoogleTokenFile:  "token",
		// No such file: the service runs without notifications.
		envMonitorURLFile: "monitor-url",
		// The fake speech of the tests calls no engine.
		envVoicevoxURL: "http://voicevox:50021",
	}
}

func TestRunNamesEachMissingVariable(t *testing.T) {
	names := []string{envSettings, envALSADevice, envMixerCard, envMixerControl, envTZ, envGoogleClientFile, envGoogleTokenFile, envMonitorURLFile, envVoicevoxURL}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			vars := validEnv(writeSettings(t))
			delete(vars, name)
			var out syncBuffer
			err := runWith(context.Background(), env(vars), &out, fakeDeps)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("run = %v, want an error that names %s", err, name)
			}
		})
	}
	t.Run("all", func(t *testing.T) {
		err := run(context.Background(), env(nil), &syncBuffer{})
		if err == nil {
			t.Fatal("run = nil, want an error")
		}
		for _, name := range names {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("run = %v, want an error that names %s", err, name)
			}
		}
	})
}

func TestRunFailsWhenSettingsDoNotLoad(t *testing.T) {
	tests := map[string]string{
		"missing file": filepath.Join(t.TempDir(), "missing.toml"),
		"bad file":     filepath.Join(t.TempDir(), "bad.toml"),
	}
	if err := os.WriteFile(tests["bad file"], []byte("not toml ["), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range tests {
		t.Run(name, func(t *testing.T) {
			err := runWith(context.Background(), env(validEnv(path)), &syncBuffer{}, fakeDeps)
			if err == nil || !strings.Contains(err.Error(), "load settings") {
				t.Fatalf("run = %v, want a load settings error", err)
			}
		})
	}
}

func TestRunFailsOnWrongVoicevoxURL(t *testing.T) {
	for _, value := range []string{"voicevox:50021", "ftp://voicevox:50021", "http://", "http://voicevox:50021/%zz"} {
		t.Run(value, func(t *testing.T) {
			vars := validEnv(writeSettings(t))
			vars[envVoicevoxURL] = value
			err := runWith(context.Background(), env(vars), &syncBuffer{}, fakeDeps)
			if err == nil || !strings.Contains(err.Error(), envVoicevoxURL) {
				t.Fatalf("run = %v, want an error that names %s", err, envVoicevoxURL)
			}
		})
	}
}

func TestRunFailsOnUnknownTimeZone(t *testing.T) {
	vars := validEnv(writeSettings(t))
	vars[envTZ] = "Asia/Tokio"
	err := runWith(context.Background(), env(vars), &syncBuffer{}, fakeDeps)
	if err == nil || !strings.Contains(err.Error(), envTZ) {
		t.Fatalf("run = %v, want an error that names %s", err, envTZ)
	}
}

func TestRunRecordsWakeTimeAndStopsWithContext(t *testing.T) {
	// Each zone has no daylight saving time, so its offset is fixed.
	tests := map[string]string{
		"Asia/Tokyo":   "+09:00",
		"Asia/Kolkata": "+05:30",
		"UTC":          "Z",
	}
	for zone, offset := range tests {
		t.Run(zone, func(t *testing.T) {
			vars := validEnv(writeSettings(t))
			vars[envTZ] = zone
			wake := runUntilWakeTime(t, vars)
			if !strings.HasSuffix(wake, "T07:00:00"+offset) {
				t.Fatalf("wake_time = %q, want 07:00 with offset %s", wake, offset)
			}
		})
	}
}

func TestRunDecidesWakeTimeFromEvents(t *testing.T) {
	vars := validEnv(writeSettingsAt(t, "23:50"))
	d := fakeDeps
	d.newSource = func(config) calendar.Source {
		return fakeSource{events: func(from time.Time) []calendar.Event {
			y, m, day := from.Date()
			return []calendar.Event{{Start: time.Date(y, m, day, 23, 30, 0, 0, from.Location())}}
		}}
	}
	lines := runUntil(t, vars, d, func(lines []logLine) bool {
		return slices.ContainsFunc(lines, isDecision("first event"))
	})
	i := slices.IndexFunc(lines, isDecision("first event"))
	// The lead time is 10 minutes by default.
	if wake := lines[i].WakeTime; !strings.HasSuffix(wake, "T23:20:00+09:00") {
		t.Fatalf("wake_time = %q, want 23:20, 10 minutes before the event", wake)
	}
}

func TestRunKeepsRunningWhenSecretFilesFail(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	client := write("client.json", `{"installed":{"client_id":"id.apps.example","client_secret":"secret",`+
		`"auth_uri":"https://accounts.example/auth","token_uri":"https://oauth2.example/token"}}`)
	token := write("token", "refresh\n")
	missing := filepath.Join(dir, "missing")
	tests := map[string]struct{ client, token string }{
		"missing client file": {missing, token},
		"bad client file":     {write("bad.json", "not json"), token},
		"missing token file":  {client, missing},
		"empty token file":    {client, write("empty", "")},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			vars := validEnv(writeSettings(t))
			vars[envGoogleClientFile] = tt.client
			vars[envGoogleTokenFile] = tt.token
			d := fakeDeps
			d.newSource = newGoogleSource
			// Two failed reads show that the service tries the files again.
			lines := runUntil(t, vars, d, func(lines []logLine) bool {
				failed := 0
				for _, l := range lines {
					if l.Msg == "calendar read failed" {
						failed++
					}
				}
				return failed >= 2 && slices.ContainsFunc(lines, isDecision("alarm setting"))
			})
			for _, l := range lines {
				if strings.Contains(l.Error, dir) {
					t.Errorf("error %q holds the path of a secret file", l.Error)
				}
			}
			i := slices.IndexFunc(lines, isDecision("alarm setting"))
			if wake := lines[i].WakeTime; !strings.HasSuffix(wake, "T07:00:00+09:00") {
				t.Fatalf("wake_time = %q, want the alarm setting 07:00", wake)
			}
		})
	}
}

// logLine is one line of the record.
type logLine struct {
	Msg      string `json:"msg"`
	Date     string `json:"date"`
	WakeTime string `json:"wake_time"`
	Reason   string `json:"reason"`
	Error    string `json:"error"`
}

// isDecision tells whether a line is a wake time decided line with reason.
func isDecision(reason string) func(logLine) bool {
	return func(l logLine) bool { return l.Msg == "wake time decided" && l.Reason == reason }
}

// runUntilWakeTime runs until the first wake time decided line, ends the
// context, checks that run returns nil, and returns the wake_time.
func runUntilWakeTime(t *testing.T, vars map[string]string) string {
	t.Helper()
	lines := runUntil(t, vars, fakeDeps, func(lines []logLine) bool {
		return slices.ContainsFunc(lines, func(l logLine) bool { return l.Msg == "wake time decided" })
	})
	line := lines[slices.IndexFunc(lines, func(l logLine) bool { return l.Msg == "wake time decided" })]
	if line.Msg != "wake time decided" || line.Date == "" || line.WakeTime == "" {
		t.Fatalf("first line = %+v, want a wake time decided line with date and wake_time", line)
	}
	return line.WakeTime
}

// runUntil runs the service with d until done takes the lines of the record.
// The service must still run then. runUntil ends the context, checks that
// run returns nil, and returns the lines.
func runUntil(t *testing.T, vars map[string]string, d deps, done func([]logLine) bool) []logLine {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out syncBuffer
	result := make(chan error, 1)
	go func() {
		result <- runWith(ctx, env(vars), &out, d)
	}()

	deadline := time.Now().Add(10 * time.Second)
	var lines []logLine
	for {
		select {
		case err := <-result:
			t.Fatalf("run = %v before the expected lines in %q", err, out.String())
		default:
		}
		lines = parseLines(t, out.String())
		if done(lines) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no expected lines in %q", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("run = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after the context ended")
	}
	return lines
}

// parseLines parses each complete line of out.
func parseLines(t *testing.T, out string) []logLine {
	t.Helper()
	var lines []logLine
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		var l logLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			// The last line can be partly written.
			continue
		}
		lines = append(lines, l)
	}
	return lines
}

// pingKey is the key of the check in the ping URL of the fake monitor.
const pingKey = "0f6e2d1c-ping-key"

// monitorRequest is one request that the fake monitor got.
type monitorRequest struct {
	method, path, body string
}

// fakeMonitor is an httptest server in the place of Healthchecks.io. It
// sends each request to requests, and answers with answer.
type fakeMonitor struct {
	requests chan monitorRequest
	urlFile  string
}

// startMonitor starts a fake monitor and writes its ping URL to a file. With
// answer nil, the monitor answers 200 at once.
func startMonitor(t *testing.T, answer http.HandlerFunc) *fakeMonitor {
	t.Helper()
	m := &fakeMonitor{requests: make(chan monitorRequest, 100)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case m.requests <- monitorRequest{r.Method, r.URL.Path, string(body)}:
		default:
		}
		if answer != nil {
			answer(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	m.urlFile = filepath.Join(t.TempDir(), "monitor-url")
	if err := os.WriteFile(m.urlFile, []byte(srv.URL+"/"+pingKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

// next returns the next request of the monitor.
func (m *fakeMonitor) next(t *testing.T) monitorRequest {
	t.Helper()
	select {
	case r := <-m.requests:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the monitor got no request")
		return monitorRequest{}
	}
}

func TestRunSendsSuccessAtStart(t *testing.T) {
	m := startMonitor(t, nil)
	vars := validEnv(writeSettings(t))
	vars[envMonitorURLFile] = m.urlFile
	var got monitorRequest
	runUntil(t, vars, fakeDeps, func(lines []logLine) bool {
		select {
		case got = <-m.requests:
			return true
		default:
			return false
		}
	})
	if got.method != http.MethodGet || got.path != "/"+pingKey {
		t.Fatalf("request = %s %s, want the success GET /%s", got.method, got.path, pingKey)
	}
}

func TestRunKeepsRunningWhenMonitorURLIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const contents = "hc-ping.example/secret-key"
	tests := map[string]string{
		"missing file":   filepath.Join(dir, "missing"),
		"directory":      dir,
		"empty file":     write("empty", " \n"),
		"not a ping URL": write("bad", contents+"\n"),
	}
	for name, path := range tests {
		t.Run(name, func(t *testing.T) {
			vars := validEnv(writeSettings(t))
			vars[envMonitorURLFile] = path
			var out syncBuffer
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- runWith(ctx, env(vars), &out, fakeDeps) }()
			waitForLines(t, &out, result, func(lines []logLine) bool {
				return slices.ContainsFunc(lines, func(l logLine) bool { return l.Msg == "monitor url unreadable" }) &&
					slices.ContainsFunc(lines, isDecision("alarm setting"))
			})
			cancel()
			if err := <-result; err != nil {
				t.Fatalf("run = %v, want nil", err)
			}
			for _, secret := range []string{contents, "secret-key", dir} {
				if strings.Contains(out.String(), secret) {
					t.Errorf("record %q holds %q", out.String(), secret)
				}
			}
		})
	}
}

func TestRunReportsFirstSettingsFailureToMonitor(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.toml")
	if err := os.WriteFile(bad, []byte("[alarm\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct{ path, reason string }{
		"missing file": {filepath.Join(dir, "missing.toml"), "no such file or directory"},
		"bad file":     {bad, "line 2"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			m := startMonitor(t, nil)
			vars := validEnv(tt.path)
			vars[envMonitorURLFile] = m.urlFile
			err := runWith(context.Background(), env(vars), &syncBuffer{}, fakeDeps)
			if err == nil || !strings.Contains(err.Error(), "load settings") {
				t.Fatalf("run = %v, want a load settings error", err)
			}
			got := m.next(t)
			if got.method != http.MethodPost || got.path != "/"+pingKey+"/fail" {
				t.Fatalf("request = %s %s, want the failure POST /%s/fail", got.method, got.path, pingKey)
			}
			if !strings.HasPrefix(got.body, "settings file unreadable: ") || !strings.Contains(got.body, tt.reason) {
				t.Errorf("body = %q, want the kind settings file unreadable with the reason %q", got.body, tt.reason)
			}
			if strings.Contains(got.body, dir) {
				t.Errorf("body = %q holds the path of the settings file", got.body)
			}
			select {
			case r := <-m.requests:
				t.Fatalf("second request %s %s, want only one", r.method, r.path)
			default:
			}
		})
	}
}

func TestRunStopsWhenMonitorDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	m := startMonitor(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	// The server waits for its handlers when it closes, and this cleanup
	// runs before that.
	t.Cleanup(func() { close(release) })
	vars := validEnv(writeSettings(t))
	vars[envMonitorURLFile] = m.urlFile
	var out syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- runWith(ctx, env(vars), &out, fakeDeps) }()
	m.next(t)
	// The wake time is still decided while the monitor does not answer.
	waitForLines(t, &out, result, func(lines []logLine) bool {
		return slices.ContainsFunc(lines, isDecision("alarm setting"))
	})
	cancel()
	stopped := time.Now()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("run = %v, want nil", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return within 15 seconds after the context ended")
	}
	// Well before the timeout of the client: the request ends with ctx.
	if took := time.Since(stopped); took > 2*time.Second {
		t.Errorf("run returned %v after the context ended, want within 2s, before the client timeout %v", took, healthchecks.Timeout)
	}
}

// waitForLines waits until done takes the lines of out. runWith must still
// run then.
func waitForLines(t *testing.T, out *syncBuffer, result <-chan error, done func([]logLine) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done(parseLines(t, out.String())) {
		select {
		case err := <-result:
			t.Fatalf("run = %v before the expected lines in %q", err, out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no expected lines in %q", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
