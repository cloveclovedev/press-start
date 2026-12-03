package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validFile = `
[alarm]
sound_file = "/sounds/alarm.mp3"
length = "90s"
volume = 70

[alarm.weekdays]
monday = "06:30"
tuesday = "none"
saturday = "08:05"

[alarm.dates]
"2026-12-24" = "05:45"
2026-12-25 = "none"

[calendar]
lead_time = "25m"
read_interval = "5m"
calendars = ["primary", "team@example.com"]

[monitor]
interval = "90s"

[brief]
style_id = 3
max_speech_wait = "45s"
`

func TestParseValid(t *testing.T) {
	s, err := Parse([]byte(validFile))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	a := s.Alarm
	if a.SoundFile != "/sounds/alarm.mp3" {
		t.Errorf("SoundFile = %q, want %q", a.SoundFile, "/sounds/alarm.mp3")
	}
	if a.Length != 90*time.Second {
		t.Errorf("Length = %v, want 1m30s", a.Length)
	}
	if a.Volume != 70 {
		t.Errorf("Volume = %d, want 70", a.Volume)
	}
	if s.Calendar.LeadTime != 25*time.Minute {
		t.Errorf("LeadTime = %v, want 25m0s", s.Calendar.LeadTime)
	}
	if s.Calendar.ReadInterval != 5*time.Minute {
		t.Errorf("ReadInterval = %v, want 5m0s", s.Calendar.ReadInterval)
	}
	if got := s.Calendar.Calendars; len(got) != 2 || got[0] != "primary" || got[1] != "team@example.com" {
		t.Errorf("Calendars = %q, want [primary team@example.com]", got)
	}
	if s.Monitor.Interval != 90*time.Second {
		t.Errorf("Monitor.Interval = %v, want 1m30s", s.Monitor.Interval)
	}
	if s.Brief.StyleID != 3 {
		t.Errorf("Brief.StyleID = %d, want 3", s.Brief.StyleID)
	}
	if s.Brief.MaxSpeechWait != 45*time.Second {
		t.Errorf("Brief.MaxSpeechWait = %v, want 45s", s.Brief.MaxSpeechWait)
	}

	wantWeekdays := [7]AlarmSetting{
		time.Monday:   {On: true, Hour: 6, Minute: 30},
		time.Saturday: {On: true, Hour: 8, Minute: 5},
	}
	if a.Weekdays != wantWeekdays {
		t.Errorf("Weekdays = %+v, want %+v", a.Weekdays, wantWeekdays)
	}

	wantDates := map[Date]AlarmSetting{
		{2026, time.December, 24}: {On: true, Hour: 5, Minute: 45},
		{2026, time.December, 25}: {},
	}
	if len(a.Dates) != len(wantDates) {
		t.Fatalf("Dates = %+v, want %+v", a.Dates, wantDates)
	}
	for d, want := range wantDates {
		got, ok := a.Dates[d]
		if !ok || got != want {
			t.Errorf("Dates[%s] = %+v (present %v), want %+v", d, got, ok, want)
		}
	}
}

func TestParseDefaultLength(t *testing.T) {
	s, err := Parse([]byte("[alarm]\nsound_file = \"a.wav\"\nvolume = 0\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if s.Alarm.Length != 3*time.Minute {
		t.Errorf("Length = %v, want 3m0s", s.Alarm.Length)
	}
	if s.Calendar.LeadTime != 10*time.Minute {
		t.Errorf("LeadTime = %v, want 10m0s", s.Calendar.LeadTime)
	}
	if s.Calendar.ReadInterval != 15*time.Minute {
		t.Errorf("ReadInterval = %v, want 15m0s", s.Calendar.ReadInterval)
	}
	if len(s.Calendar.Calendars) != 0 {
		t.Errorf("Calendars = %q, want empty", s.Calendar.Calendars)
	}
	if s.Monitor.Interval != 5*time.Minute {
		t.Errorf("Monitor.Interval = %v, want 5m0s", s.Monitor.Interval)
	}
	// Style 0 is Shikoku Metan, style "amaama", in GET /speakers of
	// voicevox/voicevox_engine:cpu-0.25.2.
	if s.Brief.StyleID != 0 {
		t.Errorf("Brief.StyleID = %d, want 0", s.Brief.StyleID)
	}
	if s.Brief.MaxSpeechWait != 30*time.Second {
		t.Errorf("Brief.MaxSpeechWait = %v, want 30s", s.Brief.MaxSpeechWait)
	}
	if s.Alarm.Weekdays != [7]AlarmSetting{} {
		t.Errorf("Weekdays = %+v, want all off", s.Alarm.Weekdays)
	}
}

func TestParseReadIntervalLimits(t *testing.T) {
	for value, want := range map[string]time.Duration{"1m": time.Minute, "24h": 24 * time.Hour} {
		t.Run(value, func(t *testing.T) {
			s, err := Parse([]byte("[alarm]\nsound_file = \"a.wav\"\nvolume = 0\n[calendar]\nread_interval = \"" + value + "\"\n"))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if s.Calendar.ReadInterval != want {
				t.Errorf("ReadInterval = %v, want %v", s.Calendar.ReadInterval, want)
			}
		})
	}
}

func TestParseSoundFileExtension(t *testing.T) {
	for _, name := range []string{"a.mp3", "a.MP3", "a.wav", "a.Wav"} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte("[alarm]\nsound_file = \"" + name + "\"\nvolume = 50\n"))
			if err != nil {
				t.Errorf("Parse: %v", err)
			}
		})
	}
}

func TestParseInvalid(t *testing.T) {
	const base = "[alarm]\nsound_file = \"a.mp3\"\nvolume = 50\n"
	tests := []struct {
		name    string
		file    string
		wantKey string
		// wantDetail names only the known key and the reason, because the
		// detail leaves the home server.
		wantDetail string
	}{
		{"unknown top key", base + "[other]\nx = 1\n", "other", "unknown key [redacted]"},
		{"unknown alarm key", "[alarm]\nsound_file = \"a.mp3\"\nvolume = 50\nloud = true\n", "alarm.loud", "unknown key alarm.[redacted]"},
		{"bad time hour", base + "[alarm.weekdays]\nmonday = \"24:00\"\n", "alarm.weekdays.monday", "alarm.weekdays.monday: [redacted] is not \"HH:MM\" or \"none\""},
		{"bad time minute", base + "[alarm.weekdays]\nfriday = \"07:60\"\n", "alarm.weekdays.friday", "alarm.weekdays.friday: [redacted] is not \"HH:MM\" or \"none\""},
		{"bad time form", base + "[alarm.weekdays]\nmonday = \"7:00\"\n", "alarm.weekdays.monday", "alarm.weekdays.monday: [redacted] is not \"HH:MM\" or \"none\""},
		{"bad time word", base + "[alarm.weekdays]\nmonday = \"off\"\n", "alarm.weekdays.monday", "alarm.weekdays.monday: [redacted] is not \"HH:MM\" or \"none\""},
		{"bad date time", base + "[alarm.dates]\n\"2026-12-24\" = \"25:00\"\n", "alarm.dates.\"2026-12-24\"", "alarm.dates.[redacted]: [redacted] is not \"HH:MM\" or \"none\""},
		{"bad date", base + "[alarm.dates]\n\"2026-02-30\" = \"07:00\"\n", "alarm.dates.\"2026-02-30\"", "alarm.dates.[redacted]: date is not in the form 2006-01-02"},
		{"bad date form", base + "[alarm.dates]\n\"12/24\" = \"07:00\"\n", "alarm.dates.\"12/24\"", "alarm.dates.[redacted]: date is not in the form 2006-01-02"},
		{"bad weekday", base + "[alarm.weekdays]\nmon = \"07:00\"\n", "alarm.weekdays.mon", "alarm.weekdays.[redacted]: unknown weekday"},
		{"zero length", base + "length = \"0s\"\n", "alarm.length", "alarm.length: [redacted] is not more than 0"},
		{"negative length", base + "length = \"-1m\"\n", "alarm.length", "alarm.length: [redacted] is not more than 0"},
		{"bad length", base + "length = \"three\"\n", "alarm.length", "alarm.length: [redacted] is not a duration"},
		{"zero lead time", base + "[calendar]\nlead_time = \"0s\"\n", "calendar.lead_time", "calendar.lead_time: [redacted] is not more than 0"},
		{"negative lead time", base + "[calendar]\nlead_time = \"-5m\"\n", "calendar.lead_time", "calendar.lead_time: [redacted] is not more than 0"},
		{"bad lead time", base + "[calendar]\nlead_time = \"ten\"\n", "calendar.lead_time", "calendar.lead_time: [redacted] is not a duration"},
		{"monitor interval at the gap", base + "[monitor]\ninterval = \"12s\"\n", "monitor.interval", "monitor.interval: [redacted] is not more than 12s"},
		{"monitor interval below the gap", base + "[monitor]\ninterval = \"5s\"\n", "monitor.interval", "monitor.interval: [redacted] is not more than 12s"},
		{"negative monitor interval", base + "[monitor]\ninterval = \"-5m\"\n", "monitor.interval", "monitor.interval: [redacted] is not more than 12s"},
		{"bad monitor interval", base + "[monitor]\ninterval = \"often\"\n", "monitor.interval", "monitor.interval: [redacted] is not a duration"},
		{"unknown monitor key", base + "[monitor]\nurl = \"x\"\n", "monitor.url", "unknown key monitor.[redacted]"},
		{"zero read interval", base + "[calendar]\nread_interval = \"0s\"\n", "calendar.read_interval", "calendar.read_interval: [redacted] is less than 1m0s"},
		{"read interval too short", base + "[calendar]\nread_interval = \"59s\"\n", "calendar.read_interval", "calendar.read_interval: [redacted] is less than 1m0s"},
		{"read interval too long", base + "[calendar]\nread_interval = \"24h0m1s\"\n", "calendar.read_interval", "calendar.read_interval: [redacted] is more than 24h0m0s"},
		{"bad read interval", base + "[calendar]\nread_interval = \"often\"\n", "calendar.read_interval", "calendar.read_interval: [redacted] is not a duration"},
		{"empty calendar ID", base + "[calendar]\ncalendars = [\"primary\", \"\"]\n", "calendar.calendars[1]", "calendar.calendars[1]: empty calendar ID"},
		{"calendars not a list", base + "[calendar]\ncalendars = \"primary\"\n", "calendars", "parse settings file: line 5: calendar.calendars: cannot decode the TOML"},
		{"unknown calendar key", base + "[calendar]\nlead = \"5m\"\n", "calendar.lead", "unknown key calendar.[redacted]"},
		{"negative style id", base + "[brief]\nstyle_id = -1\n", "brief.style_id", "brief.style_id: [redacted] is not 0 or more"},
		{"style id not an integer", base + "[brief]\nstyle_id = \"zero\"\n", "brief.style_id", "parse settings file: line 5: brief.style_id: cannot decode the TOML"},
		{"negative max speech wait", base + "[brief]\nmax_speech_wait = \"-1s\"\n", "brief.max_speech_wait", "brief.max_speech_wait: [redacted] is less than 0"},
		{"max speech wait too long", base + "[brief]\nmax_speech_wait = \"5m1s\"\n", "brief.max_speech_wait", "brief.max_speech_wait: [redacted] is more than 5m0s"},
		{"bad max speech wait", base + "[brief]\nmax_speech_wait = \"soon\"\n", "brief.max_speech_wait", "brief.max_speech_wait: [redacted] is not a duration"},
		{"unknown brief key", base + "[brief]\nvoice = 1\n", "brief.voice", "unknown key brief.[redacted]"},
		{"missing volume", "[alarm]\nsound_file = \"a.mp3\"\n", "alarm.volume", "alarm.volume: missing"},
		{"volume too high", "[alarm]\nsound_file = \"a.mp3\"\nvolume = 101\n", "alarm.volume", "alarm.volume: [redacted] is not from 0 to 100"},
		{"volume too low", "[alarm]\nsound_file = \"a.mp3\"\nvolume = -1\n", "alarm.volume", "alarm.volume: [redacted] is not from 0 to 100"},
		{"bad sound file", "[alarm]\nsound_file = \"a.ogg\"\nvolume = 50\n", "alarm.sound_file", "alarm.sound_file: [redacted] is not an .mp3 or .wav file"},
		{"missing sound file", "[alarm]\nvolume = 50\n", "alarm.sound_file", "alarm.sound_file: [redacted] is not an .mp3 or .wav file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.file))
			if err == nil {
				t.Fatal("Parse: got no error")
			}
			if !strings.Contains(err.Error(), tt.wantKey) {
				t.Errorf("error %q does not name %s", err, tt.wantKey)
			}
			if got := ErrorDetail(err); got != tt.wantDetail {
				t.Errorf("detail = %q, want %q", got, tt.wantDetail)
			}
		})
	}
}

func TestParseMaxSpeechWaitBounds(t *testing.T) {
	base := "[alarm]\nsound_file = \"a.mp3\"\nvolume = 50\n[brief]\n"
	for _, want := range []time.Duration{0, 5 * time.Minute} {
		s, err := Parse([]byte(base + "max_speech_wait = \"" + want.String() + "\"\n"))
		if err != nil {
			t.Fatalf("Parse %s: %v", want, err)
		}
		if s.Brief.MaxSpeechWait != want {
			t.Errorf("Brief.MaxSpeechWait = %v, want %v", s.Brief.MaxSpeechWait, want)
		}
	}
}

func TestLoadRelativeSoundFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.toml")
	want := filepath.Join(dir, "sounds", "a.mp3")
	if err := os.Mkdir(filepath.Join(dir, "sounds"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, want, "")
	writeFile(t, path, "[alarm]\nsound_file = \"sounds/a.mp3\"\nvolume = 50\n")
	s, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s.Alarm.SoundFile != want {
		t.Errorf("SoundFile = %q, want %q", s.Alarm.SoundFile, want)
	}
}

func TestLoadAbsoluteSoundFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.toml")
	abs := filepath.Join(t.TempDir(), "a.wav")
	writeFile(t, abs, "")
	writeFile(t, path, "[alarm]\nsound_file = '"+abs+"'\nvolume = 50\n")
	s, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s.Alarm.SoundFile != abs {
		t.Errorf("SoundFile = %q, want %q", s.Alarm.SoundFile, abs)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.toml")); err == nil {
		t.Fatal("Load: got no error")
	}
}

func TestLoadSoundFileNotFound(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.toml")
	writeFile(t, path, "[alarm]\nsound_file = \"missing.mp3\"\nvolume = 50\n")
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load: got no error")
	}
	if !strings.Contains(err.Error(), "alarm.sound_file") {
		t.Errorf("error %q does not name alarm.sound_file", err)
	}
	if got, want := ErrorDetail(err), "alarm.sound_file: stat [redacted]: no such file or directory"; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
}

func TestLoadSoundFileNotRegular(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.toml")
	if err := os.Mkdir(filepath.Join(dir, "dir.mp3"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "[alarm]\nsound_file = \"dir.mp3\"\nvolume = 50\n")
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load: got no error")
	}
	if !strings.Contains(err.Error(), "alarm.sound_file") {
		t.Errorf("error %q does not name alarm.sound_file", err)
	}
	if got, want := ErrorDetail(err), "alarm.sound_file: [redacted] is not a regular file"; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
