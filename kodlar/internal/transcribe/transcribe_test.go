package transcribe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"arkvid/internal/config"
	"arkvid/internal/subtitle"
)

func TestFormatVTTAndRoundTrip(t *testing.T) {
	cues := []subtitle.Cue{
		{StartSec: 1.25, EndSec: 4.5, Text: "Merhaba çevrimdışı dünya."},
		{StartSec: 3661.005, EndSec: 3665.9, Text: "Bir saat bir dakika sonra."},
	}
	vtt := FormatVTT(cues)
	if !strings.HasPrefix(vtt, "WEBVTT\n\n") {
		t.Fatalf("missing WEBVTT header: %q", vtt)
	}
	if !strings.Contains(vtt, "01:01:01.005 --> 01:01:05.900") {
		t.Fatalf("unexpected timestamp formatting: %q", vtt)
	}
	parsed, err := subtitle.ParseVTT(strings.NewReader(vtt))
	if err != nil {
		t.Fatalf("ParseVTT roundtrip: %v", err)
	}
	if len(parsed) != 2 || parsed[1].Text != cues[1].Text {
		t.Fatalf("unexpected roundtrip cues: %+v", parsed)
	}
}

func TestListModelsDetectsLocalBin(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.ModelsDir = dir

	// Drop a fake 2MB local model file
	fake := make([]byte, 2*1024*1024)
	if err := os.WriteFile(filepath.Join(dir, "ggml-small-q5_1.bin"), fake, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ggml-custom-tr.bin"), fake, 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(cfg, nil, nil)
	models := mgr.ListModels()

	var sawSmallInstalled, sawCustom bool
	for _, m := range models {
		if m.ID == "small" && m.Installed {
			sawSmallInstalled = true
		}
		if m.ID == "custom-tr" && m.Installed {
			sawCustom = true
		}
	}
	if !sawSmallInstalled || !sawCustom {
		t.Fatalf("expected small & custom-tr installed, got %+v", models)
	}
}
