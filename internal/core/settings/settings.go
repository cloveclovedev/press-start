// Package settings reads the settings file of press-start into checked values.
//
// The settings file is one TOML file. It holds an alarm setting for each
// weekday and for single dates, and how the calendar events are used.
package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// DefaultLength is the length of the alarm sound when the file sets none.
const DefaultLength = 3 * time.Minute

// DefaultLeadTime is the lead time when the file sets none.
const DefaultLeadTime = 10 * time.Minute

// DefaultReadInterval is how often the calendar is read when the file sets
// none.
const DefaultReadInterval = 15 * time.Minute

// MinReadInterval is the shortest read interval. A read that takes longer
// than the interval is stopped, so a shorter interval leaves a slow calendar
// no time to answer.
const MinReadInterval = time.Minute

// MaxReadInterval is the longest read interval. A read covers today and
// tomorrow, so a longer interval leaves days without a read.
const MaxReadInterval = 24 * time.Hour

// DefaultMonitorInterval is the interval of the regular monitor
// notification when the file sets none.
const DefaultMonitorInterval = 5 * time.Minute

// MinMonitorGap is the shortest time between two monitor notifications. The
// monitor service takes at most 5 notifications of one check per minute.
const MinMonitorGap = 12 * time.Second

// DefaultStyleID is the voice of the briefing when the file sets none:
// Shikoku Metan, style "amaama", in GET /speakers of
// voicevox/voicevox_engine:cpu-0.25.2.
const DefaultStyleID = 0

// DefaultMaxSpeechWait is how long the briefing may wait for its speech after
// the alarm sound when the file sets none.
const DefaultMaxSpeechWait = 30 * time.Second

// MaxMaxSpeechWait is the longest wait for the speech. A longer wait leaves
// the user in silence between the alarm sound and the briefing.
const MaxMaxSpeechWait = 5 * time.Minute

// Settings holds the checked contents of the settings file.
type Settings struct {
	Alarm    Alarm
	Calendar Calendar
	Monitor  Monitor
	Brief    Brief
}

// Brief holds how the briefing is spoken.
type Brief struct {
	// StyleID is the voice of the speech engine. It is 0 or more.
	StyleID int
	// MaxSpeechWait is how long the briefing waits for its speech after the
	// alarm sound ends, from 0 to MaxMaxSpeechWait. A speech that is not
	// ready then is skipped.
	MaxSpeechWait time.Duration
}

// Monitor holds how press-start notifies the external monitor.
type Monitor struct {
	// Interval is the time between two regular notifications. It is more
	// than MinMonitorGap.
	Interval time.Duration
}

// Calendar holds how the calendar events decide the wake time.
type Calendar struct {
	// LeadTime is how long before the start of the first event the user
	// wakes.
	LeadTime time.Duration
	// ReadInterval is how long it takes from the start of one read of the
	// calendar to the start of the next. A read that takes longer is stopped.
	ReadInterval time.Duration
	// Calendars holds the IDs of the calendars to read. Empty means the main
	// calendar of the user.
	Calendars []string
}

// Alarm holds the alarm settings and how the alarm sound plays.
type Alarm struct {
	// SoundFile is the path of the alarm sound, an MP3 or WAV file.
	SoundFile string
	// Length is how long the alarm sound plays.
	Length time.Duration
	// Volume is the speaker volume, from 0 to 100.
	Volume int
	// Weekdays holds the alarm setting for each weekday. A weekday that the
	// file leaves out is off.
	Weekdays [7]AlarmSetting
	// Dates holds the alarm settings for single dates. A date setting wins
	// over the weekday setting, so an off date setting is kept here too.
	Dates map[Date]AlarmSetting
}

// AlarmSetting is the alarm setting of one day: a time of day, or off.
type AlarmSetting struct {
	// On is false when the setting is "none".
	On     bool
	Hour   int
	Minute int
}

// Date is a calendar date without a time zone.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// String returns the date in the form 2006-01-02.
func (d Date) String() string {
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, int(d.Month), d.Day)
}

type fileSettings struct {
	Alarm    fileAlarm    `toml:"alarm"`
	Calendar fileCalendar `toml:"calendar"`
	Monitor  fileMonitor  `toml:"monitor"`
	Brief    fileBrief    `toml:"brief"`
}

type fileBrief struct {
	StyleID       *int    `toml:"style_id"`
	MaxSpeechWait *string `toml:"max_speech_wait"`
}

type fileMonitor struct {
	Interval *string `toml:"interval"`
}

type fileCalendar struct {
	LeadTime     *string  `toml:"lead_time"`
	ReadInterval *string  `toml:"read_interval"`
	Calendars    []string `toml:"calendars"`
}

type fileAlarm struct {
	SoundFile string            `toml:"sound_file"`
	Length    *string           `toml:"length"`
	Volume    *int              `toml:"volume"`
	Weekdays  map[string]string `toml:"weekdays"`
	Dates     map[string]string `toml:"dates"`
}

var weekdayKeys = map[string]time.Weekday{
	"sunday":    time.Sunday,
	"monday":    time.Monday,
	"tuesday":   time.Tuesday,
	"wednesday": time.Wednesday,
	"thursday":  time.Thursday,
	"friday":    time.Friday,
	"saturday":  time.Saturday,
}

// Load reads and checks the settings file at path. A relative sound_file is
// relative to the directory of the settings file. The sound file must be a
// regular file, so a wrong path is found when the settings file is read.
func Load(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, wrong("read settings file: "+pathDetail(err), fmt.Errorf("read settings file: %w", err))
	}
	s, err := Parse(data)
	if err != nil {
		return Settings{}, err
	}
	if !filepath.IsAbs(s.Alarm.SoundFile) {
		s.Alarm.SoundFile = filepath.Join(filepath.Dir(path), s.Alarm.SoundFile)
	}
	info, err := os.Stat(s.Alarm.SoundFile)
	if err != nil {
		return Settings{}, wrong("alarm.sound_file: "+pathDetail(err), fmt.Errorf("alarm.sound_file: %w", err))
	}
	if !info.Mode().IsRegular() {
		return Settings{}, wrong("alarm.sound_file: "+placeholder+" is not a regular file",
			fmt.Errorf("alarm.sound_file: %q is not a regular file", s.Alarm.SoundFile))
	}
	return s, nil
}

// Parse checks the contents of a settings file. Each error names the key
// that is wrong.
func Parse(data []byte) (Settings, error) {
	var f fileSettings
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return Settings{}, wrong(tomlDetail(err), fmt.Errorf("parse settings file: %w", err))
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return Settings{}, wrong("unknown key "+unknownKeyDetail(undecoded[0]), fmt.Errorf("unknown key %s", undecoded[0]))
	}

	a := Alarm{Length: DefaultLength, Dates: map[Date]AlarmSetting{}}

	ext := strings.ToLower(filepath.Ext(f.Alarm.SoundFile))
	if ext != ".mp3" && ext != ".wav" {
		return Settings{}, wrong("alarm.sound_file: "+placeholder+" is not an .mp3 or .wav file",
			fmt.Errorf("alarm.sound_file: %q is not an .mp3 or .wav file", f.Alarm.SoundFile))
	}
	a.SoundFile = f.Alarm.SoundFile

	if f.Alarm.Length != nil {
		d, err := time.ParseDuration(*f.Alarm.Length)
		if err != nil {
			return Settings{}, wrong("alarm.length: "+placeholder+" is not a duration", fmt.Errorf("alarm.length: %w", err))
		}
		if d <= 0 {
			return Settings{}, wrong("alarm.length: "+placeholder+" is not more than 0", fmt.Errorf("alarm.length: %s is not more than 0", d))
		}
		a.Length = d
	}

	if f.Alarm.Volume == nil {
		err := errors.New("alarm.volume: missing")
		return Settings{}, wrong(err.Error(), err)
	}
	if v := *f.Alarm.Volume; v < 0 || v > 100 {
		return Settings{}, wrong("alarm.volume: "+placeholder+" is not from 0 to 100", fmt.Errorf("alarm.volume: %d is not from 0 to 100", v))
	}
	a.Volume = *f.Alarm.Volume

	for key, value := range f.Alarm.Weekdays {
		day, ok := weekdayKeys[key]
		if !ok {
			return Settings{}, wrong("alarm.weekdays."+placeholder+": unknown weekday", fmt.Errorf("alarm.weekdays.%s: unknown weekday", key))
		}
		setting, err := parseAlarmSetting(value)
		if err != nil {
			return Settings{}, wrong("alarm.weekdays."+key+": "+placeholder+badSetting, fmt.Errorf("alarm.weekdays.%s: %w", key, err))
		}
		a.Weekdays[day] = setting
	}

	for key, value := range f.Alarm.Dates {
		t, err := time.Parse(time.DateOnly, key)
		if err != nil {
			return Settings{}, wrong("alarm.dates."+placeholder+": date is not in the form 2006-01-02",
				fmt.Errorf("alarm.dates.%q: date is not in the form 2006-01-02", key))
		}
		setting, err := parseAlarmSetting(value)
		if err != nil {
			return Settings{}, wrong("alarm.dates."+placeholder+": "+placeholder+badSetting, fmt.Errorf("alarm.dates.%q: %w", key, err))
		}
		a.Dates[Date{Year: t.Year(), Month: t.Month(), Day: t.Day()}] = setting
	}

	c := Calendar{LeadTime: DefaultLeadTime, ReadInterval: DefaultReadInterval}
	if f.Calendar.LeadTime != nil {
		d, err := time.ParseDuration(*f.Calendar.LeadTime)
		if err != nil {
			return Settings{}, wrong("calendar.lead_time: "+placeholder+" is not a duration", fmt.Errorf("calendar.lead_time: %w", err))
		}
		if d <= 0 {
			return Settings{}, wrong("calendar.lead_time: "+placeholder+" is not more than 0",
				fmt.Errorf("calendar.lead_time: %s is not more than 0", d))
		}
		c.LeadTime = d
	}
	if f.Calendar.ReadInterval != nil {
		d, err := time.ParseDuration(*f.Calendar.ReadInterval)
		if err != nil {
			return Settings{}, wrong("calendar.read_interval: "+placeholder+" is not a duration", fmt.Errorf("calendar.read_interval: %w", err))
		}
		if d < MinReadInterval {
			return Settings{}, wrong(fmt.Sprintf("calendar.read_interval: %s is less than %s", placeholder, MinReadInterval),
				fmt.Errorf("calendar.read_interval: %s is less than %s", d, MinReadInterval))
		}
		if d > MaxReadInterval {
			return Settings{}, wrong(fmt.Sprintf("calendar.read_interval: %s is more than %s", placeholder, MaxReadInterval),
				fmt.Errorf("calendar.read_interval: %s is more than %s", d, MaxReadInterval))
		}
		c.ReadInterval = d
	}
	for i, id := range f.Calendar.Calendars {
		if id == "" {
			err := fmt.Errorf("calendar.calendars[%d]: empty calendar ID", i)
			return Settings{}, wrong(err.Error(), err)
		}
	}
	// A copy, so that a caller that changes its list leaves the settings as
	// they are.
	c.Calendars = slices.Clone(f.Calendar.Calendars)

	mon := Monitor{Interval: DefaultMonitorInterval}
	if f.Monitor.Interval != nil {
		d, err := time.ParseDuration(*f.Monitor.Interval)
		if err != nil {
			return Settings{}, wrong("monitor.interval: "+placeholder+" is not a duration", fmt.Errorf("monitor.interval: %w", err))
		}
		if d <= MinMonitorGap {
			return Settings{}, wrong(fmt.Sprintf("monitor.interval: %s is not more than %s", placeholder, MinMonitorGap),
				fmt.Errorf("monitor.interval: %s is not more than %s", d, MinMonitorGap))
		}
		mon.Interval = d
	}

	b := Brief{StyleID: DefaultStyleID, MaxSpeechWait: DefaultMaxSpeechWait}
	if f.Brief.StyleID != nil {
		if id := *f.Brief.StyleID; id < 0 {
			return Settings{}, wrong("brief.style_id: "+placeholder+" is not 0 or more", fmt.Errorf("brief.style_id: %d is not 0 or more", id))
		}
		b.StyleID = *f.Brief.StyleID
	}
	if f.Brief.MaxSpeechWait != nil {
		d, err := time.ParseDuration(*f.Brief.MaxSpeechWait)
		if err != nil {
			return Settings{}, wrong("brief.max_speech_wait: "+placeholder+" is not a duration", fmt.Errorf("brief.max_speech_wait: %w", err))
		}
		if d < 0 {
			return Settings{}, wrong("brief.max_speech_wait: "+placeholder+" is less than 0",
				fmt.Errorf("brief.max_speech_wait: %s is less than 0", d))
		}
		if d > MaxMaxSpeechWait {
			return Settings{}, wrong(fmt.Sprintf("brief.max_speech_wait: %s is more than %s", placeholder, MaxMaxSpeechWait),
				fmt.Errorf("brief.max_speech_wait: %s is more than %s", d, MaxMaxSpeechWait))
		}
		b.MaxSpeechWait = d
	}

	return Settings{Alarm: a, Calendar: c, Monitor: mon, Brief: b}, nil
}

// badSetting is the reason of the only error of parseAlarmSetting, after the
// value.
const badSetting = ` is not "HH:MM" or "none"`

// parseAlarmSetting reads "HH:MM" or "none".
func parseAlarmSetting(value string) (AlarmSetting, error) {
	if value == "none" {
		return AlarmSetting{}, nil
	}
	bad := fmt.Errorf("%q is not \"HH:MM\" or \"none\"", value)
	if len(value) != 5 || value[2] != ':' {
		return AlarmSetting{}, bad
	}
	hour, ok1 := twoDigits(value[0:2])
	minute, ok2 := twoDigits(value[3:5])
	if !ok1 || !ok2 || hour > 23 || minute > 59 {
		return AlarmSetting{}, bad
	}
	return AlarmSetting{On: true, Hour: hour, Minute: minute}, nil
}

func twoDigits(s string) (int, bool) {
	if s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' {
		return 0, false
	}
	return int(s[0]-'0')*10 + int(s[1]-'0'), true
}

// placeholder takes the place of each path, value, and unknown key in the
// detail of an error.
const placeholder = "[redacted]"

// fileError is an error of the settings file. Its text names the paths, the
// values, and the keys of the file, for the log. Its detail is the same
// error with a placeholder in their place, because the detail leaves the
// home server, and a mistyped calendar ID or path must not leave with it.
type fileError struct {
	err    error
	detail string
}

func (e *fileError) Error() string { return e.err.Error() }
func (e *fileError) Unwrap() error { return e.err }

func wrong(detail string, err error) error {
	return &fileError{err: err, detail: detail}
}

// ErrorDetail returns the detail of an error of Load. The detail names only
// the known keys and the reason, so it can leave the home server.
func ErrorDetail(err error) string {
	var fe *fileError
	if errors.As(err, &fe) {
		return fe.detail
	}
	return placeholder
}

// pathDetail returns the reason of a file error without the path.
func pathDetail(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Op + " " + placeholder + ": " + pe.Err.Error()
	}
	return placeholder
}

// tomlPosition finds the line and the last key in the text of a TOML decode
// error that is not a toml.ParseError.
var tomlPosition = regexp.MustCompile(`^toml: (?:line (\d+) )?\(last key "([^"]*)"\)`)

// tomlDetail returns the detail of a TOML error: the line, the last key when
// the key is known, and a fixed reason. The message of the TOML library can
// hold a value of the file, so the detail leaves the message out.
func tomlDetail(err error) string {
	var line int
	var key string
	var pe toml.ParseError
	if errors.As(err, &pe) {
		line, key = pe.Position.Line, pe.LastKey
	} else if m := tomlPosition.FindStringSubmatch(err.Error()); m != nil {
		line, _ = strconv.Atoi(m[1])
		key = m[2]
	}
	detail := "parse settings file: "
	if line > 0 {
		detail += fmt.Sprintf("line %d: ", line)
	}
	if knownKeys[key] {
		detail += key + ": "
	}
	return detail + "cannot decode the TOML"
}

// unknownKeyDetail returns an unknown key with its known start kept, such as
// "calendar.[redacted]".
func unknownKeyDetail(key toml.Key) string {
	for i := len(key) - 1; i > 0; i-- {
		if known := key[:i].String(); knownKeys[known] {
			return known + "." + placeholder
		}
	}
	return placeholder
}

// knownKeys holds every key that the settings file may have.
var knownKeys = func() map[string]bool {
	keys := map[string]bool{}
	addKeys(reflect.TypeFor[fileSettings](), "", keys)
	for day := range weekdayKeys {
		keys["alarm.weekdays."+day] = true
	}
	return keys
}()

func addKeys(t reflect.Type, prefix string, keys map[string]bool) {
	for f := range t.Fields() {
		key := prefix + f.Tag.Get("toml")
		keys[key] = true
		if f.Type.Kind() == reflect.Struct {
			addKeys(f.Type, key+".", keys)
		}
	}
}
