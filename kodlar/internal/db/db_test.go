package db

import (
	"context"
	"testing"
)

func TestStoreUpsertAndFTS5Search(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	vidID, err := store.UpsertVideo(ctx, UpsertVideoInput{
		Channel: &Channel{
			Source:    "youtube",
			ChannelID: "UC_SURVIVAL_01",
			Name:      "Hayatta Kalma Rehberi",
			URL:       "https://youtube.com/channel/UC_SURVIVAL_01",
		},
		Video: Video{
			Source:        "youtube",
			SourceID:      "abc123XYZ",
			UploaderName:  "Hayatta Kalma Rehberi",
			Title:         "Doğada Su Arıtma Yöntemleri",
			Description:   "Aktif karbon, kum ve kaynatma ile güvenli içme suyu hazırlama rehberi.",
			UploadDate:    "20260115",
			DurationSec:   620,
			Width:         1920,
			Height:        1080,
			VideoCodec:    "h264",
			AudioCodec:    "aac",
			FilesizeBytes: 42_000_000,
			DirPath:       "youtube/Hayatta_Kalma [UC_SURVIVAL_01]/2026/20260115_Su_Aritma [abc123XYZ]",
			VideoFile:     "video.mp4",
			ThumbnailFile: "thumbnail.jpg",
			OriginalURL:   "https://www.youtube.com/watch?v=abc123XYZ",
			Language:      "tr",
		},
		Chapters: []Chapter{
			{Idx: 0, Title: "Giriş", StartSec: 0, EndSec: 60},
			{Idx: 1, Title: "Kömür Filtresi Yapımı", StartSec: 60, EndSec: 360},
		},
		Subtitles: []Subtitle{
			{Lang: "tr", Label: "Türkçe", IsAuto: false, Format: "vtt", FilePath: "subs.tr.vtt"},
			{Lang: "en", Label: "English", IsAuto: true, Format: "vtt", FilePath: "subs.en.vtt"},
		},
		Cues: []SubtitleCue{
			{Lang: "tr", StartSec: 12.5, EndSec: 16.0, Text: "Önce bulanık suyu temiz bir bezden süzüyoruz."},
			{Lang: "tr", StartSec: 145.0, EndSec: 150.2, Text: "Suyu en az üç dakika boyunca fokurdayarak kaynatmak bakterileri öldürür."},
			{Lang: "en", StartSec: 145.0, EndSec: 150.2, Text: "Boiling water vigorously for three minutes kills pathogens."},
		},
		Checksums: []FileChecksum{
			{RelPath: "video.mp4", SHA256: "deadbeef", SizeBytes: 42_000_000, Status: "ok"},
		},
	})
	if err != nil {
		t.Fatalf("UpsertVideo: %v", err)
	}
	if vidID <= 0 {
		t.Fatalf("expected positive video id, got %d", vidID)
	}

	// Verify Turkish diacritic-insensitive FTS5 search in subtitle cues ("bakteri" / "suyu")
	hits, err := store.Search(ctx, "fokurdayarak kaynatmak", "", 10)
	if err != nil {
		t.Fatalf("Search subtitle: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
	if len(hits[0].CueMatches) != 1 || hits[0].CueMatches[0].StartSec != 145.0 {
		t.Fatalf("expected cue match at 145.0s, got %+v", hits[0].CueMatches)
	}

	// Verify diacritic removal ("aritma" matches "Arıtma" / "su" matches "Su")
	hits2, err := store.Search(ctx, "karbon", "", 10)
	if err != nil {
		t.Fatalf("Search metadata: %v", err)
	}
	if len(hits2) != 1 || hits2[0].Video.SourceID != "abc123XYZ" {
		t.Fatalf("expected metadata hit for 'karbon', got %+v", hits2)
	}

	// Verify English subtitle search
	hitsEN, err := store.Search(ctx, "pathogens", "en", 10)
	if err != nil {
		t.Fatalf("Search EN: %v", err)
	}
	if len(hitsEN) != 1 || len(hitsEN[0].CueMatches) != 1 {
		t.Fatalf("expected EN subtitle hit, got %+v", hitsEN)
	}

	// Verify stats
	stats, err := store.GetStats(ctx)
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if stats.TotalVideos != 1 || stats.TotalChannels != 1 || stats.TotalSubtitles != 2 || stats.TotalCues != 3 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	// Verify job persistence and crash recovery
	job, err := store.CreateJob(ctx, DownloadJob{URL: "https://youtube.com/watch?v=test"})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	job.Status = "downloading"
	if err := store.UpdateJob(ctx, job); err != nil {
		t.Fatalf("UpdateJob: %v", err)
	}
	requeued, err := store.RequeueInterruptedJobs(ctx)
	if err != nil || requeued != 1 {
		t.Fatalf("expected 1 requeued job, got %d (%v)", requeued, err)
	}
	next, err := store.NextQueuedJob(ctx)
	if err != nil || next == nil || next.ID != job.ID {
		t.Fatalf("expected next queued job %d, got %+v (%v)", job.ID, next, err)
	}
}
