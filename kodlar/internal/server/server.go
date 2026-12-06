package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"arkvid/internal/archive"
	"arkvid/internal/config"
	"arkvid/internal/db"
	"arkvid/internal/doctor"
	"arkvid/internal/queue"
	"arkvid/internal/source"
	"arkvid/internal/transcribe"
	"arkvid/internal/updater"
)

//go:embed all:web
var embeddedWeb embed.FS

// Server exposes the offline-first HTTP API, Range media streaming, SSE live updates, and embedded Web UI.
type Server struct {
	cfg         config.Config
	store       *db.Store
	archiver    *archive.Manager
	queue       *queue.Manager
	transcriber *transcribe.Manager
	updater     *updater.Updater
	onRestart   func()
	mux         *http.ServeMux
}

// New constructs the HTTP server handler.
func New(cfg config.Config, store *db.Store, archiver *archive.Manager, qm *queue.Manager, tm *transcribe.Manager) *Server {
	s := &Server{
		cfg:         cfg,
		store:       store,
		archiver:    archiver,
		queue:       qm,
		transcriber: tm,
		updater:     updater.New(),
		mux:         http.NewServeMux(),
	}
	s.routes()
	return s
}

// SetRestartHandler registers a callback invoked after a self-update replaces the binary.
func (s *Server) SetRestartHandler(fn func()) {
	s.onRestart = fn
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	// API endpoints
	s.mux.HandleFunc("GET /api/version", s.handleVersion)
	s.mux.HandleFunc("GET /api/stats", s.handleStats)
	s.mux.HandleFunc("GET /api/doctor", s.handleDoctor)
	s.mux.HandleFunc("GET /api/channels", s.handleChannels)
	s.mux.HandleFunc("GET /api/videos", s.handleListVideos)
	s.mux.HandleFunc("GET /api/videos/{id}", s.handleGetVideo)
	s.mux.HandleFunc("PATCH /api/videos/{id}", s.handleUpdateVideo)
	s.mux.HandleFunc("DELETE /api/videos/{id}", s.handleDeleteVideo)
	s.mux.HandleFunc("GET /api/videos/{id}/cues", s.handleGetVideoCues)
	s.mux.HandleFunc("GET /api/videos/{id}/info", s.handleGetVideoInfo)
	s.mux.HandleFunc("POST /api/videos/{id}/subtitles", s.handleUploadSubtitle)
	s.mux.HandleFunc("GET /api/videos/{id}/subtitles/{lang}/export", s.handleExportSubtitle)
	s.mux.HandleFunc("POST /api/videos/{id}/transcribe", s.handleStartTranscribe)
	s.mux.HandleFunc("GET /api/videos/{id}/transcribe/checkpoints", s.handleGetTranscribeCheckpoints)
	s.mux.HandleFunc("PUT /api/videos/{id}/progress", s.handleSaveWatchProgress)
	s.mux.HandleFunc("POST /api/videos/{id}/progress", s.handleSaveWatchProgress)
	s.mux.HandleFunc("GET /api/search", s.handleSearch)

	s.mux.HandleFunc("GET /api/transcribe/models", s.handleListTranscribeModels)
	s.mux.HandleFunc("POST /api/transcribe/models/{id}/download", s.handleDownloadTranscribeModel)
	s.mux.HandleFunc("GET /api/transcribe/jobs", s.handleListTranscribeJobs)
	s.mux.HandleFunc("DELETE /api/transcribe/jobs/{id}", s.handleCancelTranscribeJob)

	s.mux.HandleFunc("GET /api/jobs", s.handleListJobs)
	s.mux.HandleFunc("POST /api/jobs", s.handleCreateJob)
	s.mux.HandleFunc("POST /api/jobs/{id}/retry", s.handleRetryJob)
	s.mux.HandleFunc("DELETE /api/jobs/{id}", s.handleDeleteJob)
	s.mux.HandleFunc("GET /api/events", s.handleSSE)

	s.mux.HandleFunc("POST /api/verify", s.handleVerifyAll)
	s.mux.HandleFunc("POST /api/verify/{id}", s.handleVerifyVideo)
	s.mux.HandleFunc("POST /api/reindex", s.handleReindex)

	s.mux.HandleFunc("GET /api/update/check", s.handleUpdateCheck)
	s.mux.HandleFunc("POST /api/update/apply", s.handleUpdateApply)
	s.mux.HandleFunc("POST /api/update/ytdlp", s.handleUpdateYTDLP)

	// Media streaming endpoints (HTTP Range supported natively via http.ServeContent)
	s.mux.HandleFunc("GET /media/{id}/video", s.handleMediaVideo)
	s.mux.HandleFunc("GET /media/{id}/thumb", s.handleMediaThumb)
	s.mux.HandleFunc("GET /media/{id}/sub/{lang}", s.handleMediaSubtitle)

	// Embedded offline Web UI
	webFS, err := fs.Sub(embeddedWeb, "web")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(webFS))
	s.mux.Handle("GET /", fileServer)
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"version": config.Version,
		"os":      runtime.GOOS,
		"arch":    runtime.GOARCH,
	})
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.store.GetStats(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	rep := doctor.Run(r.Context(), s.cfg.YTDLPPath, s.cfg.FFmpegPath, s.cfg.FFprobePath)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := s.store.ListChannels(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if channels == nil {
		channels = []db.Channel{}
	}
	writeJSON(w, http.StatusOK, channels)
}

func (s *Server) handleListVideos(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	chID, _ := strconv.ParseInt(q.Get("channel_id"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	videos, err := s.store.ListVideos(r.Context(), db.ListVideosFilter{
		ChannelID: chID,
		Source:    q.Get("source"),
		SortBy:    q.Get("sort"),
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if videos == nil {
		videos = []db.Video{}
	}
	writeJSON(w, http.StatusOK, videos)
}

func (s *Server) handleGetVideo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	detail, err := s.store.GetVideoByID(r.Context(), id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if detail.Chapters == nil {
		detail.Chapters = []db.Chapter{}
	}
	if detail.Subtitles == nil {
		detail.Subtitles = []db.Subtitle{}
	}
	if detail.Checksums == nil {
		detail.Checksums = []db.FileChecksum{}
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleGetVideoCues(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	lang := r.URL.Query().Get("lang")
	cues, err := s.store.ListSubtitleCues(r.Context(), id, lang)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cues == nil {
		cues = []db.SubtitleCue{}
	}
	writeJSON(w, http.StatusOK, cues)
}

func (s *Server) handleGetVideoInfo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	detail, err := s.store.GetVideoByID(r.Context(), id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	infoPath, err := s.safeMediaPath(detail.Video.DirPath, detail.Video.InfoFile)
	if err != nil {
		writeError(w, http.StatusForbidden, "geçersiz dosya yolu")
		return
	}
	data, err := os.ReadFile(infoPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "info.json bulunamadı")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

type saveProgressReq struct {
	PositionSec float64 `json:"position_sec"`
	Watched     bool    `json:"watched"`
}

func (s *Server) handleSaveWatchProgress(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	var req saveProgressReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz JSON isteği")
		return
	}
	if err := s.store.UpdateWatchProgress(r.Context(), id, req.PositionSec, req.Watched); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "video bulunamadı")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"position_sec": req.PositionSec,
		"watched":      req.Watched,
	})
}

func (s *Server) handleUpdateVideo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	var patch archive.MetadataPatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz JSON isteği")
		return
	}
	detail, err := s.archiver.UpdateVideoMetadata(r.Context(), id, patch)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if detail.Chapters == nil {
		detail.Chapters = []db.Chapter{}
	}
	if detail.Subtitles == nil {
		detail.Subtitles = []db.Subtitle{}
	}
	if detail.Checksums == nil {
		detail.Checksums = []db.FileChecksum{}
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleDeleteVideo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	// Cancel any active AI transcription job for this video before deleting its folder.
	if s.transcriber != nil {
		for _, j := range s.transcriber.ListJobs() {
			if j.VideoID == id && (j.Status == "queued" || j.Status == "downloading_model" || j.Status == "extracting" || j.Status == "transcribing") {
				_ = s.transcriber.Cancel(j.ID)
			}
		}
	}
	if err := s.archiver.DeleteVideo(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "video bulunamadı")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "deleted",
		"id":     id,
	})
}

type uploadSubtitleReq struct {
	Lang    string `json:"lang"`
	Label   string `json:"label"`
	Content string `json:"content"`
}

func (s *Server) handleUploadSubtitle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	// Allow up to 16MB for very long audiobook/lecture subtitle files.
	var req uploadSubtitleReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz altyazı isteği")
		return
	}
	detail, cueCount, err := s.archiver.SaveSubtitle(r.Context(), id, req.Lang, req.Label, req.Content)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"detail":    detail,
		"cue_count": cueCount,
	})
}

func (s *Server) handleExportSubtitle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	lang := strings.TrimSpace(r.PathValue("lang"))
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "txt"
	}

	detail, err := s.store.GetVideoByID(r.Context(), id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var subFile string
	for _, sub := range detail.Subtitles {
		if sub.Lang == lang {
			subFile = sub.FilePath
			break
		}
	}
	cues, err := s.store.ListSubtitleCues(r.Context(), id, lang)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(cues) == 0 && subFile == "" {
		writeError(w, http.StatusNotFound, "bu dilde dışa aktarılacak transkript bulunamadı")
		return
	}

	baseName := archive.SafeSlug(detail.Video.Title, 64)
	if baseName == "" {
		baseName = fmt.Sprintf("video-%d", id)
	}
	filename := fmt.Sprintf("%s.%s.%s", baseName, lang, format)

	var contentType string
	var payload []byte

	switch format {
	case "vtt":
		contentType = "text/vtt; charset=utf-8"
		if subFile != "" {
			if fullPath, pErr := s.safeMediaPath(detail.Video.DirPath, subFile); pErr == nil {
				if data, rErr := os.ReadFile(fullPath); rErr == nil {
					payload = data
				}
			}
		}
		if len(payload) == 0 {
			payload = []byte(renderCuesAsVTT(cues))
		}
	case "srt":
		contentType = "application/x-subrip; charset=utf-8"
		payload = []byte(renderCuesAsSRT(cues))
	case "txt":
		contentType = "text/plain; charset=utf-8"
		payload = []byte(renderCuesAsTXT(detail.Video, cues))
	case "md":
		contentType = "text/markdown; charset=utf-8"
		payload = []byte(renderCuesAsMarkdown(detail.Video, lang, cues))
	default:
		writeError(w, http.StatusBadRequest, "desteklenmeyen format (vtt, srt, txt veya md kullanın)")
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func formatExportTime(sec float64, sep string) string {
	if sec < 0 {
		sec = 0
	}
	totalMS := int64(math.Round(sec * 1000))
	ms := totalMS % 1000
	totalSec := totalMS / 1000
	s := totalSec % 60
	totalMin := totalSec / 60
	m := totalMin % 60
	h := totalMin / 60
	return fmt.Sprintf("%02d:%02d:%02d%s%03d", h, m, s, sep, ms)
}

func formatShortStamp(sec float64) string {
	s := int(math.Max(0, sec))
	h := s / 3600
	m := (s % 3600) / 60
	rem := s % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, rem)
	}
	return fmt.Sprintf("%02d:%02d", m, rem)
}

func renderCuesAsVTT(cues []db.SubtitleCue) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		fmt.Fprintf(&b, "%s --> %s\n%s\n\n", formatExportTime(c.StartSec, "."), formatExportTime(c.EndSec, "."), c.Text)
	}
	return b.String()
}

func renderCuesAsSRT(cues []db.SubtitleCue) string {
	var b strings.Builder
	for i, c := range cues {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, formatExportTime(c.StartSec, ","), formatExportTime(c.EndSec, ","), c.Text)
	}
	return b.String()
}

func renderCuesAsTXT(v db.Video, cues []db.SubtitleCue) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", v.Title)
	if v.UploaderName != "" {
		fmt.Fprintf(&b, "%s\n", v.UploaderName)
	}
	b.WriteString(strings.Repeat("=", 40) + "\n\n")
	for i, c := range cues {
		b.WriteString(strings.TrimSpace(c.Text))
		if (i+1)%6 == 0 {
			b.WriteString("\n\n")
		} else {
			b.WriteString(" ")
		}
	}
	b.WriteString("\n")
	return b.String()
}

func renderCuesAsMarkdown(v db.Video, lang string, cues []db.SubtitleCue) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", v.Title)
	fmt.Fprintf(&b, "- **Kanal:** %s\n", v.UploaderName)
	if v.UploadDate != "" {
		fmt.Fprintf(&b, "- **Tarih:** %s\n", v.UploadDate)
	}
	fmt.Fprintf(&b, "- **Dil:** %s\n", strings.ToUpper(lang))
	if v.OriginalURL != "" {
		fmt.Fprintf(&b, "- **Kaynak:** %s\n", v.OriginalURL)
	}
	b.WriteString("\n## Transkript\n\n")
	for _, c := range cues {
		fmt.Fprintf(&b, "- **[%s]** %s\n", formatShortStamp(c.StartSec), strings.TrimSpace(c.Text))
	}
	return b.String()
}

func (s *Server) handleListTranscribeModels(w http.ResponseWriter, r *http.Request) {
	if s.transcriber == nil {
		writeError(w, http.StatusServiceUnavailable, "transkripsiyon motoru yapılandırılmamış")
		return
	}
	avail, reason := s.transcriber.EngineAvailable()
	writeJSON(w, http.StatusOK, map[string]any{
		"available": avail,
		"reason":    reason,
		"models":    s.transcriber.ListModels(),
	})
}

func (s *Server) handleDownloadTranscribeModel(w http.ResponseWriter, r *http.Request) {
	if s.transcriber == nil {
		writeError(w, http.StatusServiceUnavailable, "transkripsiyon motoru yapılandırılmamış")
		return
	}
	modelID := r.PathValue("id")
	mi, err := s.transcriber.DownloadModelAsync(context.Background(), modelID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, mi)
}

func (s *Server) handleListTranscribeJobs(w http.ResponseWriter, r *http.Request) {
	if s.transcriber == nil {
		writeJSON(w, http.StatusOK, []transcribe.Job{})
		return
	}
	writeJSON(w, http.StatusOK, s.transcriber.ListJobs())
}

type startTranscribeReq struct {
	Lang    string `json:"lang"`
	ModelID string `json:"model_id"`
	Restart bool   `json:"restart"`
}

func (s *Server) handleStartTranscribe(w http.ResponseWriter, r *http.Request) {
	if s.transcriber == nil {
		writeError(w, http.StatusServiceUnavailable, "transkripsiyon motoru yapılandırılmamış")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	var req startTranscribeReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz JSON isteği")
		return
	}
	job, err := s.transcriber.Enqueue(r.Context(), id, req.Lang, req.ModelID, req.Restart)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleGetTranscribeCheckpoints(w http.ResponseWriter, r *http.Request) {
	if s.transcriber == nil {
		writeJSON(w, http.StatusOK, []transcribe.Checkpoint{})
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	cps, err := s.transcriber.GetCheckpoints(r.Context(), id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cps == nil {
		cps = []transcribe.Checkpoint{}
	}
	writeJSON(w, http.StatusOK, cps)
}

func (s *Server) handleCancelTranscribeJob(w http.ResponseWriter, r *http.Request) {
	if s.transcriber == nil {
		writeError(w, http.StatusServiceUnavailable, "transkripsiyon motoru yapılandırılmamış")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz iş ID")
		return
	}
	if err := s.transcriber.Cancel(id); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	lang := strings.TrimSpace(r.URL.Query().Get("lang"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if q == "" {
		writeJSON(w, http.StatusOK, []db.SearchHit{})
		return
	}
	hits, err := s.store.Search(r.Context(), q, lang, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if hits == nil {
		hits = []db.SearchHit{}
	}
	writeJSON(w, http.StatusOK, hits)
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.store.ListJobs(r.Context(), 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if jobs == nil {
		jobs = []db.DownloadJob{}
	}
	writeJSON(w, http.StatusOK, jobs)
}

type createJobReq struct {
	URL                string `json:"url"`
	MaxHeight          int    `json:"max_height,omitempty"`
	CookiesFromBrowser string `json:"cookies_from_browser,omitempty"`
	SleepSeconds       int    `json:"sleep_seconds,omitempty"`
	TranscodeFallback  *bool  `json:"transcode_fallback,omitempty"`
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var req createJobReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz JSON isteği")
		return
	}
	job, err := s.queue.Enqueue(r.Context(), req.URL, source.DownloadOptions{
		MaxHeight:          req.MaxHeight,
		CookiesFromBrowser: req.CookiesFromBrowser,
		SleepSeconds:       req.SleepSeconds,
		TranscodeFallback:  req.TranscodeFallback,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, job)
}

func (s *Server) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz iş ID")
		return
	}
	job, err := s.queue.Retry(r.Context(), id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "iş bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz iş ID")
		return
	}
	if err := s.queue.CancelOrDelete(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "SSE desteklenmiyor")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.queue.Subscribe()
	defer unsub()

	var tCh <-chan transcribe.Event
	var tUnsub func()
	if s.transcriber != nil {
		tCh, tUnsub = s.transcriber.Subscribe()
		defer tUnsub()
	}

	// Send initial ping
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	keepAlive := time.NewTicker(20 * time.Second)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case ev := <-ch:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		case tev := <-tCh:
			data, err := json.Marshal(tev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", tev.Type, data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleVerifyAll(w http.ResponseWriter, r *http.Request) {
	summary, err := s.archiver.VerifyAll(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleVerifyVideo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz video ID")
		return
	}
	rep, err := s.archiver.VerifyVideo(r.Context(), id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "video bulunamadı")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleReindex(w http.ResponseWriter, r *http.Request) {
	res, err := s.archiver.Reindex(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	res, err := s.updater.Check(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	var opts updater.ApplyOptions
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&opts)
	}
	res, err := s.updater.ApplyWithOptions(r.Context(), opts)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
	if res.Updated && s.onRestart != nil {
		go func() {
			time.Sleep(500 * time.Millisecond)
			s.onRestart()
		}()
	}
}

func (s *Server) handleUpdateYTDLP(w http.ResponseWriter, r *http.Request) {
	ver, err := s.updater.UpdateYTDLP(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"version": ver,
		"message": fmt.Sprintf("yt-dlp güncellendi (%s)", ver),
	})
}

// --- Media Serving (HTTP Range capable & Path-Traversal Safe) ---

func (s *Server) handleMediaVideo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	detail, err := s.store.GetVideoByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	fullPath, err := s.safeMediaPath(detail.Video.DirPath, detail.Video.VideoFile)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	s.serveFileWithRange(w, r, fullPath, "video/mp4")
}

func (s *Server) handleMediaThumb(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	detail, err := s.store.GetVideoByID(r.Context(), id)
	if err != nil || detail.Video.ThumbnailFile == "" {
		http.NotFound(w, r)
		return
	}
	fullPath, err := s.safeMediaPath(detail.Video.DirPath, detail.Video.ThumbnailFile)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ctype := mime.TypeByExtension(filepath.Ext(fullPath))
	if ctype == "" {
		ctype = "image/jpeg"
	}
	s.serveFileWithRange(w, r, fullPath, ctype)
}

func (s *Server) handleMediaSubtitle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	lang := r.PathValue("lang")
	detail, err := s.store.GetVideoByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var subFile string
	for _, sub := range detail.Subtitles {
		if sub.Lang == lang {
			subFile = sub.FilePath
			break
		}
	}
	if subFile == "" {
		http.NotFound(w, r)
		return
	}
	fullPath, err := s.safeMediaPath(detail.Video.DirPath, subFile)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	s.serveFileWithRange(w, r, fullPath, "text/vtt; charset=utf-8")
}

func (s *Server) safeMediaPath(relDir, fileName string) (string, error) {
	absRoot, err := filepath.Abs(s.cfg.ArchiveDir)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(absRoot, filepath.FromSlash(relDir), filepath.Base(fileName))
	absTarget, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(absTarget, absRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("path escape attempt")
	}
	return absTarget, nil
}

func (s *Server) serveFileWithRange(w http.ResponseWriter, r *http.Request, fullPath, contentType string) {
	f, err := os.Open(fullPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
