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

func TestCheckpointSaveAndResumeState(t *testing.T) {
	dir := t.TempDir()

	// Write partial VTT covering chunks 0 and 1 (0..1200s) plus a trailing cue beyond cutoff
	cues := []subtitle.Cue{
		{StartSec: 10, EndSec: 15, Text: "Birinci bölüm satırı"},
		{StartSec: 650, EndSec: 655, Text: "İkinci bölüm satırı"},
		{StartSec: 1250, EndSec: 1255, Text: "Kesilmiş üçüncü bölüm artığı"},
	}
	if err := os.WriteFile(filepath.Join(dir, "subs.tr.vtt"), []byte(FormatVTT(cues)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveCheckpoint(dir, Checkpoint{
		VideoID:         8,
		Lang:            "tr",
		ModelID:         "large-v3-turbo",
		ChunkSeconds:    chunkSeconds,
		CompletedChunks: 2,
		TotalChunks:     10,
		CueCount:        2,
	}); err != nil {
		t.Fatal(err)
	}

	// Resume should start at chunk 2 and keep only cues < 1200s
	start, kept, lang := loadResumeState(dir, "tr", 10, false)
	if start != 2 || lang != "tr" || len(kept) != 2 {
		t.Fatalf("unexpected resume state: start=%d lang=%q kept=%+v", start, lang, kept)
	}

	// Restart=true should wipe checkpoint and start from chunk 0
	start2, kept2, _ := loadResumeState(dir, "tr", 10, true)
	if start2 != 0 || len(kept2) != 0 {
		t.Fatalf("expected fresh start on restart=true, got start=%d kept=%d", start2, len(kept2))
	}
	if len(readCheckpointsInDir(dir)) != 0 {
		t.Fatalf("expected checkpoint deleted after restart=true")
	}
}
