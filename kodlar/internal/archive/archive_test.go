package archive

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"arkvid/internal/config"
	"arkvid/internal/db"
	"arkvid/internal/source"
	"arkvid/internal/source/youtube"
)

func TestCommitVerifyAndFullReindexRecovery(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.ArchiveDir = root
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewManager(cfg, store)

	// Prepare a fake staged video folder
	staging := filepath.Join(cfg.StagingDir(), "job-1")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "video.mp4"), []byte("fake mp4 payload for testing"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "thumbnail.jpg"), []byte("fake jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	vtt := "WEBVTT\n\n00:00:10.000 --> 00:00:14.000\nAcil durumda turnike nasıl uygulanır.\n"
	if err := os.WriteFile(filepath.Join(staging, "subs.tr.vtt"), []byte(vtt), 0o644); err != nil {
		t.Fatal(err)
	}

	meta := youtube.YTInfoJSON{
		ID:          "VID_999",
		Title:       "İlk Yardım: Turnike Uygulaması",
		Description: "Hayat kurtaran temel ilk yardım bilgisi.",
		Channel:     "Tıp Arşivi",
		ChannelID:   "UC_MED_1",
		UploadDate:  "20260501",
		Duration:    320,
		Width:       1920,
		Height:      1080,
		VCodec:      "h264",
		ACodec:      "aac",
		WebpageURL:  "https://www.youtube.com/watch?v=VID_999",
		Language:    "tr",
		Chapters:    []youtube.YTChapterJSON{{Title: "Giriş", StartTime: 0, EndTime: 30}},
	}
	metaBytes, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(staging, "info.json"), metaBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	vidID, relDir, err := mgr.CommitStaged(ctx, staging, source.StagedVideo{
		Source:        "youtube",
		SourceID:      meta.ID,
		ChannelID:     meta.ChannelID,
		UploaderName:  meta.Channel,
		Title:         meta.Title,
		Description:   meta.Description,
		UploadDate:    meta.UploadDate,
		DurationSec:   320,
		Width:         1920,
		Height:        1080,
		VideoCodec:    "h264",
		AudioCodec:    "aac",
		OriginalURL:   meta.WebpageURL,
		Language:      "tr",
		VideoFile:     "video.mp4",
		ThumbnailFile: "thumbnail.jpg",
		InfoFile:      "info.json",
		Chapters:      []source.StagedChapter{{Title: "Giriş", StartSec: 0, EndSec: 30}},
		Subtitles:     []source.StagedSubtitle{{Lang: "tr", IsAuto: false, FilePath: "subs.tr.vtt"}},
	})
	if err != nil {
		t.Fatalf("CommitStaged: %v", err)
	}
	if vidID <= 0 || relDir == "" {
		t.Fatalf("unexpected commit result: id=%d dir=%q", vidID, relDir)
	}

	// Verify all files pass SHA-256 check
	summary, err := mgr.VerifyAll(ctx)
	if err != nil {
		t.Fatalf("VerifyAll: %v", err)
	}
	if summary.OKVideos != 1 || summary.CorruptedVideos != 0 {
		t.Fatalf("expected 1 OK video, got %+v", summary)
	}

	// Simulate disaster: wipe DB tables and recover completely from disk via Reindex!
	reidx, err := mgr.Reindex(ctx)
	if err != nil {
		t.Fatalf("Reindex: %v", err)
	}
	if reidx.IndexedVideos != 1 || len(reidx.Errors) > 0 {
		t.Fatalf("unexpected reindex result: %+v", reidx)
	}

	// Confirm FTS5 subtitle search works after recovery
	hits, err := store.Search(ctx, "turnike", "", 10)
	if err != nil {
		t.Fatalf("Search after reindex: %v", err)
	}
	if len(hits) != 1 || len(hits[0].CueMatches) != 1 || hits[0].CueMatches[0].StartSec != 10.0 {
		t.Fatalf("expected cue match at 10s after reindex, got %+v", hits)
	}

	// Corrupt 1 byte on disk and ensure VerifyAll catches it
	videoDiskPath := filepath.Join(root, relDir, "video.mp4")
	if err := os.WriteFile(videoDiskPath, []byte("fake mp4 payload for testinX"), 0o644); err != nil {
		t.Fatal(err)
	}
	summary2, err := mgr.VerifyAll(ctx)
	if err != nil {
		t.Fatalf("VerifyAll after corruption: %v", err)
	}
	if summary2.CorruptedVideos != 1 {
		t.Fatalf("expected 1 corrupted video, got %+v", summary2)
	}
}
