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
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	// The zone data is in the binary, so TZ loads without zone data on the
	// host or in the image.
	_ "time/tzdata"

	"github.com/mkuri/press-start/internal/alarm"
	"github.com/mkuri/press-start/internal/core/calendar"
	"github.com/mkuri/press-start/internal/core/settings"
	"github.com/mkuri/press-start/internal/platform/alsa"
	"github.com/mkuri/press-start/internal/platform/google"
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
	location     *time.Location
}

// newPlayerFunc makes the player of the alarm sound from the config.
type newPlayerFunc func(cfg config) alarm.Player

// newSourceFunc makes the calendar source from the config.
type newSourceFunc func(cfg config) calendar.Source

// deps makes the parts of the service that touch the outside, so that a test
// can replace them.
type deps struct {
	clock     alarm.Clock
	newPlayer newPlayerFunc
	newSource newSourceFunc
}

// run reads the environment and runs the calendar poller and the scheduler
// until ctx ends. It returns
// nil when ctx ends.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	return runWith(ctx, getenv, stdout, deps{clock: alarm.SystemClock{}, newPlayer: newALSAPlayer, newSource: newGoogleSource})
}

func newALSAPlayer(cfg config) alarm.Player {
	return &alsa.Player{Device: cfg.alsaDevice, Card: cfg.mixerCard, Control: cfg.mixerControl}
}

func newGoogleSource(cfg config) calendar.Source {
	return google.NewCalendarSource(cfg.clientFile, cfg.tokenFile)
}

// runWith runs the service with the parts that d makes. The calendar source
// reads the secret files when it needs a new access token, also after each
// failed read, so a secret file that is missing or wrong is a failed calendar
// read and does not stop the service: the wake
// time then comes from the last events, or from the alarm setting only.
func runWith(ctx context.Context, getenv func(string) string, stdout io.Writer, d deps) error {
	cfg, err := readConfig(getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(stdout, nil))
	store, err := settings.NewStore(cfg.settingsPath, logger)
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}
	poller := &alarm.Poller{
		Clock:    d.clock,
		Settings: store,
		Source:   d.newSource(cfg),
		Logger:   logger,
		Location: cfg.location,
	}
	s := &alarm.Scheduler{
		Clock:    d.clock,
		Settings: store,
		Events:   poller,
		Player:   d.newPlayer(cfg),
		Logger:   logger,
		Location: cfg.location,
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pollerDone := make(chan error, 1)
	go func() { pollerDone <- poller.Run(ctx) }()
	err = s.Run(ctx)
	// The poller stops with the scheduler, and runWith returns after the
	// poller, so that no record follows the return.
	cancel()
	pollErr := <-pollerDone
	if err != nil && !errors.Is(err, ctx.Err()) {
		return err
	}
	if pollErr != nil && !errors.Is(pollErr, ctx.Err()) {
		return pollErr
	}
	return nil
}

// readConfig reads the variables and loads the time zone of TZ. Its error
// names each missing variable, or TZ when the zone does not load.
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
	}
	tz := get(envTZ)
	if len(missing) > 0 {
		return config{}, fmt.Errorf("missing environment variables: %s", strings.Join(missing, ", "))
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
