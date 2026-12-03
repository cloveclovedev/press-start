// Command press-start is the service of the home server. It takes every value
// of the home server from environment variables, and records as JSON lines on
// standard output.
//
// "press-start auth -client <path>" gets the Google refresh token once, on a
// computer with a browser, and prints it to standard output.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	// The zone data is in the binary, so TZ loads without zone data on the
	// host or in the image.
	_ "time/tzdata"

	"github.com/mkuri/press-start/internal/alarm"
	"github.com/mkuri/press-start/internal/brief"
	"github.com/mkuri/press-start/internal/core/calendar"
	"github.com/mkuri/press-start/internal/core/monitor"
	"github.com/mkuri/press-start/internal/core/settings"
	"github.com/mkuri/press-start/internal/platform/alsa"
	"github.com/mkuri/press-start/internal/platform/google"
	"github.com/mkuri/press-start/internal/platform/healthchecks"
	"github.com/mkuri/press-start/internal/platform/voicevox"
)

// The environment variables of the service. All are required.
const (
	envSettings     = "PRESS_START_SETTINGS"
	envALSADevice   = "PRESS_START_ALSA_DEVICE"
	envMixerCard    = "PRESS_START_ALSA_MIXER_CARD"
	envMixerControl = "PRESS_START_ALSA_MIXER_CONTROL"
	// The paths of the OAuth client JSON file and of the refresh token file.
	// The secrets come in as files, so that no secret value is in the
	// environment of the process.
	envGoogleClientFile = "PRESS_START_GOOGLE_CLIENT_FILE"
	envGoogleTokenFile  = "PRESS_START_GOOGLE_TOKEN_FILE"
	// envMonitorURLFile is the path of the file with the ping URL of the
	// monitor. The URL holds the key of the check, so it is a secret too.
	envMonitorURLFile = "PRESS_START_MONITOR_URL_FILE"
	// envVoicevoxURL is the address of the VOICEVOX engine that speaks the
	// briefing.
	envVoicevoxURL = "PRESS_START_VOICEVOX_URL"
	// envTZ is the time zone of the wake time. The process reads it too, but
	// Go uses UTC without an error when the zone does not load, so run loads
	// it again and stops on an error.
	envTZ = "TZ"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if len(os.Args) > 1 && os.Args[1] == "auth" {
		if err := runAuth(ctx, os.Args[2:], os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "press-start auth:", err)
			stop()
			os.Exit(1)
		}
		return
	}
	if err := run(ctx, os.Getenv, os.Stdout); err != nil {
		slog.New(slog.NewJSONHandler(os.Stdout, nil)).Error("press-start stopped", "error", err)
		stop()
		os.Exit(1)
	}
}

// config holds the values that the environment gives.
type config struct {
	settingsPath string
	alsaDevice   string
	mixerCard    string
	mixerControl string
	clientFile   string
	tokenFile    string
	monitorFile  string
	voicevoxURL  string
	location     *time.Location
}

// newPlayerFunc makes the player of the alarm sound from the config.
type newPlayerFunc func(cfg config) alarm.Player

// newSourceFunc makes the calendar source from the config.
type newSourceFunc func(cfg config) calendar.Source

// newSpeechFunc makes the speech of the briefing from the config.
type newSpeechFunc func(cfg config) brief.Speech

// deps makes the parts of the service that touch the outside, so that a test
// can replace them.
type deps struct {
	clock     alarm.Clock
	newPlayer newPlayerFunc
	newSource newSourceFunc
	newSpeech newSpeechFunc
}

// run reads the environment and runs the calendar poller, the scheduler, and
// the monitor until ctx ends. It returns nil when ctx ends.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	return runWith(ctx, getenv, stdout, deps{clock: alarm.SystemClock{}, newPlayer: newALSAPlayer, newSource: newGoogleSource, newSpeech: newVoicevoxSpeech})
}

func newALSAPlayer(cfg config) alarm.Player {
	return &alsa.Player{Device: cfg.alsaDevice, Card: cfg.mixerCard, Control: cfg.mixerControl}
}

func newGoogleSource(cfg config) calendar.Source {
	return google.NewCalendarSource(cfg.clientFile, cfg.tokenFile)
}

func newVoicevoxSpeech(cfg config) brief.Speech {
	return &voicevox.Client{BaseURL: cfg.voicevoxURL}
}

// runWith runs the service with the parts that d makes. The calendar source
// reads the secret files when it needs a new access token, also after each
// failed read, so a secret file that is missing or wrong is a failed calendar
// read and does not stop the service: the wake
// time then comes from the last events, or from the alarm setting only.
//
// A ping URL file that cannot be read does not stop the service either. The
// service then runs without notifications, and the monitor reports the
// silence.
func runWith(ctx context.Context, getenv func(string) string, stdout io.Writer, d deps) error {
	cfg, err := readConfig(getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(stdout, nil))
	notifier, err := newNotifier(cfg.monitorFile)
	if err != nil {
		logger.Error("monitor url unreadable", "error", err)
	}
	store, err := settings.NewStore(cfg.settingsPath, logger)
	if err != nil {
		// The service ends, so the monitor gets the failure now and not
		// from Run. The client stops the request after its own timeout.
		if notifier != nil {
			body := settings.UnreadableKind + ": " + settings.ErrorDetail(err)
			if err := notifier.Fail(ctx, body); err != nil {
				logger.Error("monitor notify failed", "error", err)
			}
		}
		return fmt.Errorf("load settings: %w", err)
	}
	// reporter stays a nil interface without a notifier, so that the parts
	// report nothing.
	var (
		reporter monitor.Reporter
		mon      *monitor.Monitor
	)
	if notifier != nil {
		mon = monitor.New(d.clock, store, notifier, logger)
		reporter = mon
		store.SetReporter(mon)
	}
	poller := &alarm.Poller{
		Clock:    d.clock,
		Settings: store,
		Source:   d.newSource(cfg),
		Reporter: reporter,
		Logger:   logger,
		Location: cfg.location,
	}
	s := &alarm.Scheduler{
		Clock:    d.clock,
		Settings: store,
		Events:   poller,
		Player:   d.newPlayer(cfg),
		Briefer:  &brief.Briefer{Speech: d.newSpeech(cfg)},
		Reporter: reporter,
		Logger:   logger,
		Location: cfg.location,
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pollerDone := make(chan error, 1)
	go func() { pollerDone <- poller.Run(ctx) }()
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		if mon != nil {
			// Run returns only ctx.Err(), and a stop is no failure.
			_ = mon.Run(ctx)
		}
	}()
	err = s.Run(ctx)
	// The poller and the monitor stop with the scheduler, and runWith
	// returns after them, so that no record follows the return. A request
	// to the monitor ends with ctx, so a monitor that does not answer does
	// not hold up the stop.
	cancel()
	pollErr := <-pollerDone
	<-monitorDone
	if err != nil && !errors.Is(err, ctx.Err()) {
		return err
	}
	if pollErr != nil && !errors.Is(pollErr, ctx.Err()) {
		return pollErr
	}
	return nil
}

// newNotifier reads the ping URL from the file at path, and returns the
// client of the monitor. Its error holds neither the path nor the contents of
// the file, because the contents are the key of the check.
func newNotifier(path string) (*healthchecks.Client, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, fmt.Errorf("read the ping URL file: %w", err)
	}
	// A secret file can end with a newline.
	if strings.TrimSpace(string(data)) == "" {
		return nil, errors.New("the ping URL file is empty")
	}
	return healthchecks.New(string(data))
}

// readConfig reads the variables and loads the time zone of TZ. Its error
// names each missing variable, PRESS_START_VOICEVOX_URL when it is not an
// http or https URL with a host, or TZ when the zone does not load.
func readConfig(getenv func(string) string) (config, error) {
	var missing []string
	get := func(name string) string {
		v := getenv(name)
		if v == "" {
			missing = append(missing, name)
		}
		return v
	}
	cfg := config{
		settingsPath: get(envSettings),
		alsaDevice:   get(envALSADevice),
		mixerCard:    get(envMixerCard),
		mixerControl: get(envMixerControl),
		clientFile:   get(envGoogleClientFile),
		tokenFile:    get(envGoogleTokenFile),
		monitorFile:  get(envMonitorURLFile),
		voicevoxURL:  get(envVoicevoxURL),
	}
	tz := get(envTZ)
	if len(missing) > 0 {
		return config{}, fmt.Errorf("missing environment variables: %s", strings.Join(missing, ", "))
	}
	// A wrong address would fail every briefing in silence, so it stops the
	// service at start, as a missing variable does.
	if u, err := url.Parse(cfg.voicevoxURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return config{}, fmt.Errorf("%s is not an http or https URL with a host", envVoicevoxURL)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return config{}, fmt.Errorf("load time zone %s=%q: %w", envTZ, tz, err)
	}
	cfg.location = loc
	return cfg, nil
}

// runAuth runs the subcommand auth. It prints the consent URL to stderr and
// the refresh token once to stdout. It writes the token to no file: the
// Maintainer stores it in the secret manager.
func runAuth(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return runAuthWith(ctx, args, stdout, stderr, func(u string) {
		fmt.Fprintf(stderr, "Open this URL in a browser and give consent:\n\n%s\n\n", u)
	})
}

func runAuthWith(ctx context.Context, args []string, stdout, stderr io.Writer, showURL func(string)) error {
	fs := flag.NewFlagSet("auth", flag.ContinueOnError)
	fs.SetOutput(stderr)
	client := fs.String("client", "", `path of the OAuth client JSON file (type "Desktop app")`)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *client == "" || fs.NArg() > 0 {
		fs.Usage()
		return errors.New("usage: press-start auth -client <path>")
	}
	// Port 0 takes a free port. Google accepts any port on 127.0.0.1 for a
	// client of the type "Desktop app".
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen on 127.0.0.1: %w", err)
	}
	token, err := google.RefreshToken(ctx, *client, ln, showURL)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, token)
	return err
}
