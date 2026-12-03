//go:build integration

package voicevox

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"
)

// These tests need a running engine on a network with no route to the
// internet. scripts/test-voicevox.sh starts both and runs them.

func testURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("PRESS_START_VOICEVOX_TEST_URL")
	if u == "" {
		t.Fatal("PRESS_START_VOICEVOX_TEST_URL is not set")
	}
	return u
}

// firstStyle returns a style ID from /speakers of the engine, because the
// IDs can change between versions of the engine.
func firstStyle(t *testing.T, ctx context.Context, base string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/speakers", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /speakers: %v", err)
	}
	defer resp.Body.Close()
	var speakers []struct {
		Styles []struct {
			ID int `json:"id"`
		} `json:"styles"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&speakers); err != nil {
		t.Fatalf("GET /speakers: %v", err)
	}
	if len(speakers) == 0 || len(speakers[0].Styles) == 0 {
		t.Fatal("GET /speakers: no style")
	}
	return speakers[0].Styles[0].ID
}

// sampleRate returns the sample rate of the "fmt " chunk of a WAV file.
func sampleRate(t *testing.T, wav []byte) uint32 {
	t.Helper()
	for i := 12; i+8 <= len(wav); {
		id := string(wav[i : i+4])
		size := int(binary.LittleEndian.Uint32(wav[i+4 : i+8]))
		if id == "fmt " && size >= 8 && i+16 <= len(wav) {
			return binary.LittleEndian.Uint32(wav[i+12 : i+16])
		}
		i += 8 + size + size%2
	}
	t.Fatal("the WAV file has no fmt chunk")
	return 0
}

func TestSynthesizeWithEngine(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	base := testURL(t)
	c := &Client{BaseURL: base}
	wav, err := c.Synthesize(ctx, "おはようございます。今日の最初の予定は九時からです。", firstStyle(t, ctx, base))
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if rate := sampleRate(t, wav); rate != 24000 {
		t.Errorf("sample rate = %d Hz, want 24000 Hz", rate)
	}
	// One second of 16-bit mono sound at 24000 Hz is 48000 bytes.
	if len(wav) < 48000 {
		t.Errorf("the WAV file has %d bytes, want speech of one second or more", len(wav))
	}
}

func TestNoInternet(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// An address, not a name, so that the test checks the route and not
	// only the name lookup.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://1.1.1.1/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("GET http://1.1.1.1/ = status %d, want no route to the internet", resp.StatusCode)
	}
}
