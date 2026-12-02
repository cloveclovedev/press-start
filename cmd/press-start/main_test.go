package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mkuri/press-start/internal/alarm"
	"github.com/mkuri/press-start/internal/core/calendar"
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

// fakeDeps plays nothing and reads a calendar without events.
var fakeDeps = deps{clock: fastClock{}, newPlayer: newFakePlayer, newSource: noEvents}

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
	}
}

func TestRunNamesEachMissingVariable(t *testing.T) {
	names := []string{envSettings, envALSADevice, envMixerCard, envMixerControl, envTZ, envGoogleClientFile, envGoogleTokenFile}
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
	line := lines[0]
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
