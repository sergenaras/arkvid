package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"arkvid/internal/archive"
	"arkvid/internal/config"
	"arkvid/internal/db"
	"arkvid/internal/queue"
	"arkvid/internal/source"
	"arkvid/internal/source/youtube"
	"arkvid/internal/transcribe"
)

func TestAPISearchAndRangeStreaming(t *testing.T) {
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

	archiver := archive.NewManager(cfg, store)
	reg := source.NewRegistry(youtube.New(cfg))
	qm := queue.NewManager(cfg, store, archiver, reg)
	tm := transcribe.NewManager(cfg, store, archiver)
	srv := New(cfg, store, archiver, qm, tm)

	// Stage and commit a sample video
	staging := filepath.Join(cfg.StagingDir(), "s1")
	_ = os.MkdirAll(staging, 0o755)
	videoData := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	_ = os.WriteFile(filepath.Join(staging, "video.mp4"), videoData, 0o644)
	_ = os.WriteFile(filepath.Join(staging, "info.json"), []byte(`{"id":"v1","title":"Solar Panel Kurulumu"}`), 0o644)
	_ = os.WriteFile(filepath.Join(staging, "subs.tr.vtt"), []byte("WEBVTT\n\n00:00:05.000 --> 00:00:08.000\nGüneş paneli seri bağlantısı.\n"), 0o644)

	vidID, _, err := archiver.CommitStaged(context.Background(), staging, source.StagedVideo{
		Source:       "youtube",
		SourceID:     "v1",
		ChannelID:    "ch1",
		UploaderName: "Enerji Kanalı",
		Title:        "Solar Panel Kurulumu",
		UploadDate:   "20260410",
		DurationSec:  120,
		VideoFile:    "video.mp4",
		InfoFile:     "info.json",
		Subtitles:    []source.StagedSubtitle{{Lang: "tr", FilePath: "subs.tr.vtt"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Test Search API
	req := httptest.NewRequest(http.MethodGet, "/api/search?q=seri", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("search status %d: %s", rec.Code, rec.Body.String())
	}
	var hits []db.SearchHit
	if err := json.Unmarshal(rec.Body.Bytes(), &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Video.ID != vidID {
		t.Fatalf("expected search hit for vid %d, got %+v", vidID, hits)
	}

	// Test HTTP Range streaming on /media/{id}/video
	rangeReq := httptest.NewRequest(http.MethodGet, "/media/1/video", nil)
	rangeReq.Header.Set("Range", "bytes=0-9")
	rangeRec := httptest.NewRecorder()
	srv.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", rangeRec.Code)
	}
	if rangeRec.Body.String() != "0123456789" {
		t.Fatalf("unexpected ranged body: %q", rangeRec.Body.String())
	}

	// Test WebVTT subtitle serving
	subReq := httptest.NewRequest(http.MethodGet, "/media/1/sub/tr", nil)
	subRec := httptest.NewRecorder()
	srv.ServeHTTP(subRec, subReq)
	if subRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for subtitle, got %d", subRec.Code)
	}

	// Test embedded offline Web UI assets including SVG favicon
	for _, asset := range []string{"/", "/styles.css", "/app.js", "/favicon.svg"} {
		aReq := httptest.NewRequest(http.MethodGet, asset, nil)
		aRec := httptest.NewRecorder()
		srv.ServeHTTP(aRec, aReq)
		if aRec.Code != http.StatusOK || aRec.Body.Len() == 0 {
			t.Fatalf("expected 200 non-empty asset for %s, got %d (%d bytes)", asset, aRec.Code, aRec.Body.Len())
		}
	}

	// Test version endpoint
	verReq := httptest.NewRequest(http.MethodGet, "/api/version", nil)
	verRec := httptest.NewRecorder()
	srv.ServeHTTP(verRec, verReq)
	if verRec.Code != http.StatusOK || !strings.Contains(verRec.Body.String(), `"version"`) {
		t.Fatalf("version endpoint failed: %d %s", verRec.Code, verRec.Body.String())
	}

	// Test transcript export in all 4 formats
	for _, format := range []string{"txt", "md", "srt", "vtt"} {
		exReq := httptest.NewRequest(http.MethodGet, "/api/videos/1/subtitles/tr/export?format="+format, nil)
		exRec := httptest.NewRecorder()
		srv.ServeHTTP(exRec, exReq)
		if exRec.Code != http.StatusOK || !strings.Contains(exRec.Body.String(), "seri") {
			t.Fatalf("export format=%s failed: %d %s", format, exRec.Code, exRec.Body.String())
		}
		if !strings.Contains(exRec.Header().Get("Content-Disposition"), "attachment;") {
			t.Fatalf("expected attachment header for %s, got %q", format, exRec.Header().Get("Content-Disposition"))
		}
	}

	// Test watch progress persistence endpoint (PUT + GET verification)
	progReq := httptest.NewRequest(http.MethodPost, "/api/videos/1/progress", strings.NewReader(`{"position_sec":42.5,"watched":false}`))
	progReq.Header.Set("Content-Type", "application/json")
	progRec := httptest.NewRecorder()
	srv.ServeHTTP(progRec, progReq)
	if progRec.Code != http.StatusOK {
		t.Fatalf("progress status %d: %s", progRec.Code, progRec.Body.String())
	}
	getReq := httptest.NewRequest(http.MethodGet, "/api/videos/1", nil)
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, getReq)
	var detail db.VideoDetail
	if err := json.Unmarshal(getRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Video.WatchPositionSec != 42.5 || detail.Video.Watched {
		t.Fatalf("expected watch_position_sec=42.5, got %+v", detail.Video)
	}

	// Test metadata edit (PATCH) updates SQLite + FTS5 + info.json + SHA256SUMS
	editBody := `{"title":"Güneş Enerjisi Rehberi","uploader_name":"Enerji Kanalı","description":"Güncellenmiş açıklama","upload_date":"20260410","language":"tr"}`
	editReq := httptest.NewRequest(http.MethodPatch, "/api/videos/1", strings.NewReader(editBody))
	editReq.Header.Set("Content-Type", "application/json")
	editRec := httptest.NewRecorder()
	srv.ServeHTTP(editRec, editReq)
	if editRec.Code != http.StatusOK {
		t.Fatalf("patch status %d: %s", editRec.Code, editRec.Body.String())
	}

	// Test offline SRT subtitle upload & FTS5 indexing
	srtPayload := `{"lang":"en","label":"English","content":"1\n00:00:02,000 --> 00:00:05,000\nOffline survival solar wiring guide.\n"}`
	subUpReq := httptest.NewRequest(http.MethodPost, "/api/videos/1/subtitles", strings.NewReader(srtPayload))
	subUpReq.Header.Set("Content-Type", "application/json")
	subUpRec := httptest.NewRecorder()
	srv.ServeHTTP(subUpRec, subUpReq)
	if subUpRec.Code != http.StatusOK {
		t.Fatalf("subtitle upload status %d: %s", subUpRec.Code, subUpRec.Body.String())
	}

	// Search newly indexed SRT phrase
	s2Req := httptest.NewRequest(http.MethodGet, "/api/search?q=wiring", nil)
	s2Rec := httptest.NewRecorder()
	srv.ServeHTTP(s2Rec, s2Req)
	var hits2 []db.SearchHit
	_ = json.Unmarshal(s2Rec.Body.Bytes(), &hits2)
	if len(hits2) != 1 || hits2[0].Video.Title != "Güneş Enerjisi Rehberi" {
		t.Fatalf("expected updated title & newly indexed subtitle hit, got %+v", hits2)
	}

	// Verify SHA-256 remains 100% OK after metadata edit and subtitle upload
	vReq := httptest.NewRequest(http.MethodPost, "/api/verify", nil)
	vRec := httptest.NewRecorder()
	srv.ServeHTTP(vRec, vReq)
	if vRec.Code != http.StatusOK {
		t.Fatalf("verify status %d: %s", vRec.Code, vRec.Body.String())
	}
	var vSum archive.VerifySummary
	if err := json.Unmarshal(vRec.Body.Bytes(), &vSum); err != nil {
		t.Fatal(err)
	}
	if vSum.OKVideos != 1 || vSum.CorruptedVideos != 0 {
		t.Fatalf("expected 1 OK video after edits, got %+v", vSum)
	}

	// Test video deletion cleans disk, DB, and FTS5
	delReq := httptest.NewRequest(http.MethodDelete, "/api/videos/1", nil)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status %d: %s", delRec.Code, delRec.Body.String())
	}
	afterReq := httptest.NewRequest(http.MethodGet, "/api/videos/1", nil)
	afterRec := httptest.NewRecorder()
	srv.ServeHTTP(afterRec, afterReq)
	if afterRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", afterRec.Code)
	}
}
