// Package alsa plays sound on the speaker of the home server through ALSA.
//
// The sound plays with mpv to ALSA directly, never through PipeWire, so that
// it plays with nobody logged in. The volume is set on the ALSA mixer with
// amixer before the sound plays.
package alsa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"
)

// Runner makes the command that the player runs. Tests replace it so that
// they need no speaker.
type Runner interface {
	Command(ctx context.Context, name string, args ...string) *exec.Cmd
}

// ExecRunner runs the commands with os/exec.
type ExecRunner struct{}

// Command returns exec.CommandContext(ctx, name, args...).
func (ExecRunner) Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, name, args...)
}

// Player sets the speaker volume and plays sound.
type Player struct {
	// Device is the ALSA device that mpv plays to, such as "default" or
	// "hw:1,0".
	Device string
	// Card is the ALSA card of the mixer, such as "0".
	Card string
	// Control is the mixer control of the volume, such as "Master".
	Control string
	// Runner makes the commands. A nil Runner uses ExecRunner.
	Runner Runner
}

func (p *Player) runner() Runner {
	if p.Runner == nil {
		return ExecRunner{}
	}
	return p.Runner
}

// SetVolume sets the mixer control to percent, from 0 to 100.
func (p *Player) SetVolume(ctx context.Context, percent int) error {
	if percent < 0 || percent > 100 {
		return fmt.Errorf("alsa: volume %d is outside 0 to 100", percent)
	}
	cmd := p.runner().Command(ctx, "amixer", "-c", p.Card, "sset", p.Control, strconv.Itoa(percent)+"%")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("alsa: amixer: %w: %s", err, out)
	}
	return nil
}

// Play plays file in a loop for length, then stops mpv.
// The stop at the length is a success. Play returns an error when mpv exits
// before the length, or when ctx ends first.
func (p *Player) Play(ctx context.Context, file string, length time.Duration) error {
	if length <= 0 {
		return fmt.Errorf("alsa: length %v is not positive", length)
	}
	playCtx, cancel := context.WithTimeout(ctx, length)
	defer cancel()
	// The on-screen controller loads fonts also without a video. With no
	// writable cache directory, Fontconfig then prints its errors ahead of the
	// reason of ALSA, and the first line of the error must be that reason.
	cmd := p.runner().Command(playCtx, "mpv",
		"--ao=alsa",
		"--audio-device=alsa/"+p.Device,
		"--no-video",
		"--osc=no",
		"--loop-file=inf",
		"--really-quiet",
		file,
	)
	// The pipe of the output stays open while a child of mpv holds it.
	// WaitDelay keeps Play from waiting on it after the stop.
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("alsa: play %s: %w", file, ctx.Err())
	}
	if errors.Is(playCtx.Err(), context.DeadlineExceeded) {
		return nil
	}
	if err != nil {
		return mpvError(err, out)
	}
	return fmt.Errorf("alsa: mpv exited before the length of %v", length)
}

// PlayOnce plays audio once to its end. mpv reads audio from its standard
// input, so that nothing is written to disk. The end of audio is a success.
// PlayOnce returns an error when mpv fails, or when ctx ends first.
//
// PlayOnce can return while a Read of audio is still running. The caller
// ends that Read when it closes audio.
func (p *Player) PlayOnce(ctx context.Context, audio io.Reader) error {
	// The options are those of Play without the loop. The reason for
	// --osc=no is the same as in Play.
	cmd := p.runner().Command(ctx, "mpv",
		"--ao=alsa",
		"--audio-device=alsa/"+p.Device,
		"--no-video",
		"--osc=no",
		"--really-quiet",
		"-",
	)
	// With audio as cmd.Stdin, Wait waits for the copy to end, so a Read
	// that never returns would hold PlayOnce after ctx ends. The copy runs
	// here instead, and Wait closes the pipe when mpv exits.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("alsa: play once: %w", err)
	}
	go func() {
		// An error of the copy shows as an error of mpv, or mpv plays the
		// part that it got.
		_, _ = io.Copy(stdin, audio)
		stdin.Close()
	}()
	// The pipe of the output stays open while a child of mpv holds it.
	// WaitDelay keeps PlayOnce from waiting on it after the stop.
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("alsa: play once: %w", ctx.Err())
	}
	if err != nil {
		return mpvError(err, out)
	}
	return nil
}

// mpvError makes the error of an mpv that failed, with its output out.
func mpvError(err error, out []byte) error {
	// A quiet mpv prints nothing about a sound that it cannot play.
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(bytes.TrimSpace(out)) == 0 {
		return fmt.Errorf("alsa: mpv gave no reason: %w", err)
	}
	return fmt.Errorf("alsa: mpv: %w: %s", err, out)
}
