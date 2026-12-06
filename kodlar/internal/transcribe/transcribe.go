package transcribe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"arkvid/internal/archive"
	"arkvid/internal/config"
	"arkvid/internal/db"
	"arkvid/internal/procutil"
	"arkvid/internal/subtitle"
)

const (
	chunkSeconds = 600 // 10-minute audio chunks keep RAM small and allow incremental saving on 10h+ audiobooks
	hfBaseURL    = "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/"
)

// ModelInfo describes a local/downloadable GGML Whisper model.
type ModelInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Filename    string `json:"filename"`
	SizeMB      int    `json:"size_mb"`
	Description string `json:"description"`
	Recommended bool   `json:"recommended,omitempty"`
	Installed   bool   `json:"installed"`
	FileSize    int64  `json:"file_size,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
}

// Checkpoint records chunk-level progress on disk so interrupted AI transcriptions
// can resume cleanly from the next unfinished chunk across restarts or cancellations.
type Checkpoint struct {
	VideoID         int64     `json:"video_id"`
	Lang            string    `json:"lang"`
	ModelID         string    `json:"model_id"`
	ChunkSeconds    int       `json:"chunk_seconds"`
	CompletedChunks int       `json:"completed_chunks"`
	TotalChunks     int       `json:"total_chunks"`
	CueCount        int       `json:"cue_count"`
	Percent         float64   `json:"percent"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// Job tracks a live or completed offline AI transcription task.
type Job struct {
	ID            int64     `json:"id"`
	VideoID       int64     `json:"video_id"`
	VideoTitle    string    `json:"video_title"`
	Lang          string    `json:"lang"`
	ResolvedLang  string    `json:"resolved_lang,omitempty"`
	ModelID       string    `json:"model_id"`
	Restart       bool      `json:"restart,omitempty"`
	Status        string    `json:"status"` // "queued", "downloading_model", "extracting", "transcribing", "completed", "failed", "cancelled"
	ProgressPct   float64   `json:"progress_pct"`
	CurrentChunk  int       `json:"current_chunk"`
	TotalChunks   int       `json:"total_chunks"`
	CueCount      int       `json:"cue_count"`
	Message       string    `json:"message"`
	ErrorMsg      string    `json:"error_msg,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Event is pushed over SSE when transcription or model download progress changes.
type Event struct {
	Type    string `json:"type"` // "transcribe_update", "transcribe_chunk", "model_update"
	Job     *Job   `json:"job,omitempty"`
	ModelID string `json:"model_id,omitempty"`
	Percent float64 `json:"percent,omitempty"`
	Message string `json:"message,omitempty"`
}

var builtinModels = []ModelInfo{
	{
		ID:          "large-v3-turbo",
		Name:        "Large v3 Turbo (q5_0)",
		Filename:    "ggml-large-v3-turbo-q5_0.bin",
		SizeMB:      574,
		Description: "Türkçe, sesli kitaplar ve teknik anlatımlar için en iyi kalite/hız dengesi.",
		Recommended: true,
		DownloadURL: hfBaseURL + "ggml-large-v3-turbo-q5_0.bin",
	},
	{
		ID:          "small",
		Name:        "Small (q5_1)",
		Filename:    "ggml-small-q5_1.bin",
		SizeMB:      190,
		Description: "Daha hızlı ve hafif; orta uzunluktaki videolar için dengeli seçenek.",
		DownloadURL: hfBaseURL + "ggml-small-q5_1.bin",
	},
	{
		ID:          "base",
		Name:        "Base (q5_1)",
		Filename:    "ggml-base-q5_1.bin",
		SizeMB:      60,
		Description: "En hızlı ve en küçük model; hızlı ön izleme veya net İngilizce konuşmalar için.",
		DownloadURL: hfBaseURL + "ggml-base-q5_1.bin",
	},
}

// Manager coordinates offline Whisper model downloads and background video transcription jobs.
type Manager struct {
	cfg      config.Config
	store    *db.Store
	archiver *archive.Manager

	nextID atomic.Int64
	queue  chan int64

	mu           sync.Mutex
	jobs         map[int64]*Job
	jobOrder     []int64
	cancels      map[int64]context.CancelFunc
	downloading  map[string]bool
	subs         map[chan Event]struct{}
}

// NewManager creates an offline transcription manager.
func NewManager(cfg config.Config, store *db.Store, archiver *archive.Manager) *Manager {
	return &Manager{
		cfg:         cfg,
		store:       store,
		archiver:    archiver,
		queue:       make(chan int64, 64),
		jobs:        make(map[int64]*Job),
		cancels:     make(map[int64]context.CancelFunc),
		downloading: make(map[string]bool),
		subs:        make(map[chan Event]struct{}),
	}
}

// Start launches the single-worker background transcription loop.
func (m *Manager) Start(ctx context.Context) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case jobID := <-m.queue:
				m.runJob(ctx, jobID)
			}
		}
	}()
}

// Subscribe registers a listener for transcription and model download events.
func (m *Manager) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}
}

func (m *Manager) broadcast(ev Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// EngineAvailable checks whether whisper-cli and ffmpeg are available in PATH.
func (m *Manager) EngineAvailable() (bool, string) {
	if _, err := exec.LookPath(m.whisperBin()); err != nil {
		return false, "whisper-cli bulunamadı (Docker konteyneri ile hazır gelir)"
	}
	if _, err := exec.LookPath(m.ffmpegBin()); err != nil {
		return false, "ffmpeg bulunamadı"
	}
	return true, ""
}

func (m *Manager) whisperBin() string {
	if m.cfg.WhisperPath != "" {
		return m.cfg.WhisperPath
	}
	return "whisper-cli"
}

func (m *Manager) ffmpegBin() string {
	if m.cfg.FFmpegPath != "" {
		return m.cfg.FFmpegPath
	}
	return "ffmpeg"
}

// ListModels returns built-in models plus any manually added .bin models in ModelsDir.
func (m *Manager) ListModels() []ModelInfo {
	knownFiles := map[string]bool{}
	out := make([]ModelInfo, 0, len(builtinModels))
	for _, bm := range builtinModels {
		info := bm
		knownFiles[bm.Filename] = true
		full := filepath.Join(m.cfg.ModelsDir, bm.Filename)
		if st, err := os.Stat(full); err == nil && !st.IsDir() && st.Size() > 1_000_000 {
			info.Installed = true
			info.FileSize = st.Size()
		}
		out = append(out, info)
	}

	// Discover custom offline .bin models manually dropped into ./models/
	if entries, err := os.ReadDir(m.cfg.ModelsDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".bin") || knownFiles[e.Name()] {
				continue
			}
			st, err := e.Info()
			if err != nil || st.Size() < 1_000_000 {
				continue
			}
			id := strings.TrimSuffix(strings.TrimPrefix(e.Name(), "ggml-"), ".bin")
			out = append(out, ModelInfo{
				ID:          id,
				Name:        e.Name() + " (Yerel)",
				Filename:    e.Name(),
				SizeMB:      int(st.Size() / (1024 * 1024)),
				Description: "Yerel models dizininde tespit edilen özel GGML modeli.",
				Installed:   true,
				FileSize:    st.Size(),
			})
		}
	}
	return out
}

func (m *Manager) findModel(modelID string) (ModelInfo, bool) {
	if modelID == "" {
		modelID = "large-v3-turbo"
	}
	for _, mi := range m.ListModels() {
		if mi.ID == modelID || mi.Filename == modelID {
			return mi, true
		}
	}
	return ModelInfo{}, false
}

// DownloadModelAsync starts downloading a model into ModelsDir in the background.
func (m *Manager) DownloadModelAsync(ctx context.Context, modelID string) (ModelInfo, error) {
	mi, ok := m.findModel(modelID)
	if !ok {
		return ModelInfo{}, fmt.Errorf("bilinmeyen model: %s", modelID)
	}
	if mi.Installed {
		return mi, nil
	}
	if mi.DownloadURL == "" {
		return ModelInfo{}, fmt.Errorf("bu model için indirme adresi tanımlı değil")
	}

	m.mu.Lock()
	if m.downloading[mi.ID] {
		m.mu.Unlock()
		return mi, nil
	}
	m.downloading[mi.ID] = true
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			delete(m.downloading, mi.ID)
			m.mu.Unlock()
		}()
		_, err := m.ensureModelDownloaded(ctx, mi, func(pct float64, msg string) {
			m.broadcast(Event{Type: "model_update", ModelID: mi.ID, Percent: pct, Message: msg})
		})
		if err != nil {
			m.broadcast(Event{Type: "model_update", ModelID: mi.ID, Percent: -1, Message: "İndirme hatası: " + err.Error()})
			return
		}
		m.broadcast(Event{Type: "model_update", ModelID: mi.ID, Percent: 100, Message: "Model hazır (çevrimdışı kullanılabilir)"})
	}()

	return mi, nil
}

func (m *Manager) ensureModelDownloaded(ctx context.Context, mi ModelInfo, onProgress func(pct float64, msg string)) (string, error) {
	if err := os.MkdirAll(m.cfg.ModelsDir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(m.cfg.ModelsDir, mi.Filename)
	if st, err := os.Stat(dst); err == nil && !st.IsDir() && st.Size() > 1_000_000 {
		return dst, nil
	}
	if mi.DownloadURL == "" {
		return "", fmt.Errorf("model dosyası bulunamadı (%s)", dst)
	}

	if onProgress != nil {
		onProgress(0, fmt.Sprintf("%s modeli indiriliyor (~%d MB)...", mi.Name, mi.SizeMB))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mi.DownloadURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("model indirilemedi (çevrimdışıysanız %s dosyasını ./models/ klasörüne koyun): %w", mi.Filename, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("model indirme HTTP hatası: %d", resp.StatusCode)
	}

	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}

	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 128*1024)
	lastEmit := time.Time{}

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				_ = f.Close()
				_ = os.Remove(tmp)
				return "", wErr
			}
			downloaded += int64(n)
			if onProgress != nil && time.Since(lastEmit) >= 400*time.Millisecond {
				lastEmit = time.Now()
				var pct float64
				if total > 0 {
					pct = float64(downloaded) / float64(total) * 100
				}
				onProgress(pct, fmt.Sprintf("%s indiriliyor: %.1f / %.1f MB", mi.Name, float64(downloaded)/(1024*1024), float64(total)/(1024*1024)))
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return "", readErr
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if onProgress != nil {
		onProgress(100, mi.Name+" indirildi")
	}
	return dst, nil
}

// Enqueue schedules an offline AI transcription job for videoID.
// When restart is false (default), an unfinished checkpoint on disk is automatically resumed.
func (m *Manager) Enqueue(ctx context.Context, videoID int64, lang, modelID string, restart bool) (Job, error) {
	if ok, reason := m.EngineAvailable(); !ok {
		return Job{}, fmt.Errorf("%s", reason)
	}
	detail, err := m.store.GetVideoByID(ctx, videoID)
	if err != nil {
		return Job{}, err
	}
	if lang == "" {
		if detail.Video.Language != "" {
			lang = detail.Video.Language
		} else {
			lang = "auto"
		}
	}
	lang = strings.ToLower(strings.TrimSpace(lang))

	mi, ok := m.findModel(modelID)
	if !ok {
		return Job{}, fmt.Errorf("geçersiz model: %s", modelID)
	}

	m.mu.Lock()
	// Prevent duplicate active transcription for the same video
	for _, existing := range m.jobs {
		if existing.VideoID == videoID && (existing.Status == "queued" || existing.Status == "downloading_model" || existing.Status == "extracting" || existing.Status == "transcribing") {
			cp := *existing
			m.mu.Unlock()
			return cp, nil
		}
	}

	id := m.nextID.Add(1)
	now := time.Now().UTC()
	job := &Job{
		ID:         id,
		VideoID:    videoID,
		VideoTitle: detail.Video.Title,
		Lang:       lang,
		ModelID:    mi.ID,
		Restart:    restart,
		Status:     "queued",
		Message:    "Transkripsiyon kuyruğuna alındı",
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	m.jobs[id] = job
	m.jobOrder = append([]int64{id}, m.jobOrder...)
	cp := *job
	m.mu.Unlock()

	m.broadcast(Event{Type: "transcribe_update", Job: &cp, Message: cp.Message})
	m.queue <- id
	return cp, nil
}

// GetCheckpoints inspects the video's archive directory for any unfinished AI transcription checkpoints.
func (m *Manager) GetCheckpoints(ctx context.Context, videoID int64) ([]Checkpoint, error) {
	detail, err := m.store.GetVideoByID(ctx, videoID)
	if err != nil {
		return nil, err
	}
	absDir := filepath.Join(m.cfg.ArchiveDir, filepath.FromSlash(detail.Video.DirPath))
	return readCheckpointsInDir(absDir), nil
}

// ClearCheckpoint deletes an unfinished checkpoint file for (videoID, lang).
func (m *Manager) ClearCheckpoint(ctx context.Context, videoID int64, lang string) error {
	detail, err := m.store.GetVideoByID(ctx, videoID)
	if err != nil {
		return err
	}
	absDir := filepath.Join(m.cfg.ArchiveDir, filepath.FromSlash(detail.Video.DirPath))
	return os.Remove(checkpointPath(absDir, lang))
}

func checkpointPath(absDir, lang string) string {
	safe := strings.ToLower(strings.TrimSpace(lang))
	if safe == "" {
		safe = "auto"
	}
	return filepath.Join(absDir, fmt.Sprintf(".arkvid-transcribe.%s.json", safe))
}

func saveCheckpoint(absDir string, cp Checkpoint) error {
	if cp.TotalChunks > 0 {
		cp.Percent = float64(cp.CompletedChunks) / float64(cp.TotalChunks) * 100.0
	}
	cp.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	dst := checkpointPath(absDir, cp.Lang)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func readCheckpoint(absDir, lang string) (*Checkpoint, error) {
	data, err := os.ReadFile(checkpointPath(absDir, lang))
	if err != nil {
		return nil, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

func readCheckpointsInDir(absDir string) []Checkpoint {
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil
	}
	var out []Checkpoint
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), ".arkvid-transcribe.") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(absDir, e.Name()))
		if err != nil {
			continue
		}
		var cp Checkpoint
		if err := json.Unmarshal(data, &cp); err == nil && cp.CompletedChunks > 0 && cp.CompletedChunks < cp.TotalChunks {
			out = append(out, cp)
		}
	}
	return out
}

// loadResumeState loads any unfinished checkpoint and its previously saved VTT cues so
// transcription can continue cleanly from the next chunk without duplicating earlier cues.
func loadResumeState(absDir, lang string, totalChunks int, restart bool) (startChunk int, existingCues []subtitle.Cue, resolvedLang string) {
	resolvedLang = lang
	if restart {
		_ = os.Remove(checkpointPath(absDir, lang))
		return 0, nil, resolvedLang
	}

	var cp *Checkpoint
	if lang != "" && lang != "auto" {
		cp, _ = readCheckpoint(absDir, lang)
	}
	if cp == nil {
		// If user picked "auto" or we want to match an existing checkpoint in the folder
		for _, cand := range readCheckpointsInDir(absDir) {
			if lang == "" || lang == "auto" || cand.Lang == lang {
				c := cand
				cp = &c
				break
			}
		}
	}
	if cp == nil || cp.CompletedChunks <= 0 || cp.CompletedChunks >= totalChunks {
		return 0, nil, resolvedLang
	}

	effChunkSec := cp.ChunkSeconds
	if effChunkSec <= 0 {
		effChunkSec = chunkSeconds
	}
	if effChunkSec != chunkSeconds {
		return 0, nil, resolvedLang
	}

	if cp.Lang != "" && cp.Lang != "auto" {
		resolvedLang = cp.Lang
	}
	vttPath := filepath.Join(absDir, fmt.Sprintf("subs.%s.vtt", resolvedLang))
	cues, err := subtitle.ParseVTTFile(vttPath)
	if err != nil {
		return 0, nil, resolvedLang
	}

	cutoff := float64(cp.CompletedChunks * chunkSeconds)
	kept := make([]subtitle.Cue, 0, len(cues))
	for _, c := range cues {
		if c.StartSec < cutoff {
			kept = append(kept, c)
		}
	}
	return cp.CompletedChunks, kept, resolvedLang
}

// ListJobs returns recent/active transcription jobs (newest first).
func (m *Manager) ListJobs() []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Job, 0, len(m.jobOrder))
	for _, id := range m.jobOrder {
		if j, ok := m.jobs[id]; ok {
			out = append(out, *j)
		}
	}
	return out
}

// Cancel aborts a queued or running transcription job.
func (m *Manager) Cancel(jobID int64) error {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("transkripsiyon işi bulunamadı")
	}
	cancel := m.cancels[jobID]
	if job.Status == "queued" {
		job.Status = "cancelled"
		job.Message = "İptal edildi"
		job.UpdatedAt = time.Now().UTC()
		cp := *job
		m.mu.Unlock()
		m.broadcast(Event{Type: "transcribe_update", Job: &cp, Message: cp.Message})
		return nil
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

var (
	whisperProgressRe = regexp.MustCompile(`progress\s*=\s*(\d+)%`)
	whisperAutoLangRe = regexp.MustCompile(`auto-detected language:\s*([a-z]{2,3})`)
)

func (m *Manager) runJob(parentCtx context.Context, jobID int64) {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok || job.Status == "cancelled" {
		m.mu.Unlock()
		return
	}
	jobCtx, cancel := context.WithCancel(parentCtx)
	m.cancels[jobID] = cancel
	m.mu.Unlock()

	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.cancels, jobID)
		m.mu.Unlock()
	}()

	emit := func(evType string) {
		m.mu.Lock()
		job.UpdatedAt = time.Now().UTC()
		cp := *job
		m.mu.Unlock()
		m.broadcast(Event{Type: evType, Job: &cp, Message: cp.Message})
	}

	fail := func(err error) {
		m.mu.Lock()
		if jobCtx.Err() != nil {
			job.Status = "cancelled"
			job.Message = "Kullanıcı tarafından iptal edildi"
		} else {
			job.Status = "failed"
			job.ErrorMsg = err.Error()
			job.Message = "Hata: " + err.Error()
		}
		m.mu.Unlock()
		emit("transcribe_update")
	}

	detail, err := m.store.GetVideoByID(jobCtx, job.VideoID)
	if err != nil {
		fail(err)
		return
	}

	mi, ok := m.findModel(job.ModelID)
	if !ok {
		fail(fmt.Errorf("model bulunamadı: %s", job.ModelID))
		return
	}

	// 1. Ensure GGML model exists locally (downloads once if missing, then 100% offline forever).
	if !mi.Installed {
		m.mu.Lock()
		job.Status = "downloading_model"
		job.ProgressPct = 0
		job.Message = fmt.Sprintf("%s modeli indiriliyor...", mi.Name)
		m.mu.Unlock()
		emit("transcribe_update")
	}

	modelPath, err := m.ensureModelDownloaded(jobCtx, mi, func(pct float64, msg string) {
		m.mu.Lock()
		job.ProgressPct = pct * 0.15 // Model download shown as first 15% if needed
		job.Message = msg
		m.mu.Unlock()
		emit("transcribe_update")
	})
	if err != nil {
		fail(err)
		return
	}

	absDir := filepath.Join(m.cfg.ArchiveDir, filepath.FromSlash(detail.Video.DirPath))
	videoPath := filepath.Join(absDir, detail.Video.VideoFile)
	if _, err := os.Stat(videoPath); err != nil {
		fail(fmt.Errorf("video dosyası bulunamadı: %w", err))
		return
	}

	totalDur := detail.Video.DurationSec
	if totalDur <= 0 {
		totalDur = chunkSeconds
	}
	totalChunks := int(math.Ceil(float64(totalDur) / float64(chunkSeconds)))
	if totalChunks < 1 {
		totalChunks = 1
	}

	tmpDir, err := os.MkdirTemp(m.cfg.StagingDir(), fmt.Sprintf("whisper-%d-", jobID))
	if err != nil {
		fail(err)
		return
	}
	defer os.RemoveAll(tmpDir)

	threads := runtime.NumCPU() - 1
	if threads < 2 {
		threads = 2
	}
	if threads > 8 {
		threads = 8
	}

	startChunk, allCues, resolvedLang := loadResumeState(absDir, job.Lang, totalChunks, job.Restart)

	m.mu.Lock()
	job.TotalChunks = totalChunks
	job.CurrentChunk = startChunk
	job.CueCount = len(allCues)
	job.ResolvedLang = resolvedLang
	job.Status = "transcribing"
	if startChunk > 0 {
		job.ProgressPct = float64(startChunk) / float64(totalChunks) * 100.0
		job.Message = fmt.Sprintf("Kaldığı yerden devam ediliyor (Bölüm %d/%d)...", startChunk+1, totalChunks)
	} else {
		job.ProgressPct = 1
	}
	m.mu.Unlock()
	emit("transcribe_update")

	for chunkIdx := startChunk; chunkIdx < totalChunks; chunkIdx++ {
		if jobCtx.Err() != nil {
			fail(jobCtx.Err())
			return
		}

		offsetSec := chunkIdx * chunkSeconds
		wavPath := filepath.Join(tmpDir, fmt.Sprintf("chunk_%04d.wav", chunkIdx))
		outPrefix := filepath.Join(tmpDir, fmt.Sprintf("chunk_%04d", chunkIdx))

		m.mu.Lock()
		job.CurrentChunk = chunkIdx + 1
		job.Status = "extracting"
		job.Message = fmt.Sprintf("Bölüm %d/%d sesi hazırlanıyor...", chunkIdx+1, totalChunks)
		m.mu.Unlock()
		emit("transcribe_update")

		// Extract 16kHz mono PCM WAV slice via ffmpeg
		ffArgs := []string{
			"-y", "-hide_banner", "-loglevel", "error",
			"-ss", strconv.Itoa(offsetSec),
			"-t", strconv.Itoa(chunkSeconds),
			"-i", videoPath,
			"-vn", "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le",
			wavPath,
		}
		ffCmd := exec.CommandContext(jobCtx, m.ffmpegBin(), ffArgs...)
		procutil.HideWindow(ffCmd)
		var ffErr bytes.Buffer
		ffCmd.Stderr = &ffErr
		if err := ffCmd.Run(); err != nil {
			fail(fmt.Errorf("ffmpeg ses çıkarma hatası (bölüm %d): %w (%s)", chunkIdx+1, err, strings.TrimSpace(ffErr.String())))
			return
		}

		// Skip empty trailing chunks (e.g. slight duration rounding)
		if st, err := os.Stat(wavPath); err != nil || st.Size() < 16000 {
			_ = os.Remove(wavPath)
			continue
		}

		m.mu.Lock()
		job.Status = "transcribing"
		job.Message = fmt.Sprintf("Bölüm %d/%d metne çevriliyor (%s)...", chunkIdx+1, totalChunks, mi.ID)
		m.mu.Unlock()
		emit("transcribe_update")

		wLang := resolvedLang
		if wLang == "" {
			wLang = "auto"
		}
		wArgs := []string{
			"-m", modelPath,
			"-f", wavPath,
			"-l", wLang,
			"-t", strconv.Itoa(threads),
			"--output-vtt",
			"-of", outPrefix,
			"--print-progress",
		}

		detectedLang, err := m.runWhisperChunk(jobCtx, wArgs, func(chunkPct float64) {
			overall := (float64(chunkIdx) + chunkPct/100.0) / float64(totalChunks) * 100.0
			m.mu.Lock()
			job.ProgressPct = overall
			job.Message = fmt.Sprintf("Bölüm %d/%d metne çevriliyor (%%%d)", chunkIdx+1, totalChunks, int(chunkPct))
			m.mu.Unlock()
			emit("transcribe_update")
		})
		_ = os.Remove(wavPath)
		if err != nil {
			fail(fmt.Errorf("whisper hatası (bölüm %d): %w", chunkIdx+1, err))
			return
		}
		if (resolvedLang == "" || resolvedLang == "auto") && detectedLang != "" {
			resolvedLang = detectedLang
		}

		vttPath := outPrefix + ".vtt"
		chunkCues, err := subtitle.ParseVTTFile(vttPath)
		_ = os.Remove(vttPath)
		if err == nil && len(chunkCues) > 0 {
			for _, c := range chunkCues {
				allCues = append(allCues, subtitle.Cue{
					StartSec: c.StartSec + float64(offsetSec),
					EndSec:   c.EndSec + float64(offsetSec),
					Text:     c.Text,
				})
			}

			// Incremental save after every chunk so long audiobooks become searchable as they progress!
			saveLang := resolvedLang
			if saveLang == "" || saveLang == "auto" {
				saveLang = "tr"
			}
			label := subtitle.LanguageLabel(saveLang, false) + " (AI)"
			vttText := FormatVTT(allCues)
			if _, cueCount, saveErr := m.archiver.SaveSubtitle(parentCtx, job.VideoID, saveLang, label, vttText); saveErr == nil {
				m.mu.Lock()
				job.ResolvedLang = saveLang
				job.CueCount = cueCount
				job.ProgressPct = float64(chunkIdx+1) / float64(totalChunks) * 100.0
				m.mu.Unlock()
				emit("transcribe_chunk")
			}
		}

		// Persist chunk checkpoint even if a silent chunk produced 0 cues.
		cpLang := resolvedLang
		if cpLang == "" || cpLang == "auto" {
			cpLang = "tr"
		}
		_ = saveCheckpoint(absDir, Checkpoint{
			VideoID:         job.VideoID,
			Lang:            cpLang,
			ModelID:         mi.ID,
			ChunkSeconds:    chunkSeconds,
			CompletedChunks: chunkIdx + 1,
			TotalChunks:     totalChunks,
			CueCount:        len(allCues),
		})
	}

	if len(allCues) == 0 {
		fail(fmt.Errorf("videodan konuşma metni çıkarılamadı"))
		return
	}

	saveLang := resolvedLang
	if saveLang == "" || saveLang == "auto" {
		saveLang = "tr"
	}
	// All chunks completed — remove unfinished checkpoint file cleanly.
	_ = os.Remove(checkpointPath(absDir, saveLang))
	if job.Lang != "" && job.Lang != saveLang {
		_ = os.Remove(checkpointPath(absDir, job.Lang))
	}
	m.mu.Lock()
	job.Status = "completed"
	job.ResolvedLang = saveLang
	job.ProgressPct = 100
	job.CueCount = len(allCues)
	job.Message = fmt.Sprintf("Tamamlandı: %d satır (%s) indekslendi", len(allCues), strings.ToUpper(saveLang))
	m.mu.Unlock()
	emit("transcribe_update")
}

func (m *Manager) runWhisperChunk(ctx context.Context, args []string, onPct func(float64)) (string, error) {
	cmd := exec.CommandContext(ctx, m.whisperBin(), args...)
	procutil.HideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}

	var detectedLang string
	var langMu sync.Mutex
	var errBuf bytes.Buffer
	var lastEmit time.Time

	scanStream := func(r io.Reader, capture bool) {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			line := sc.Text()
			if capture && errBuf.Len() < 8192 {
				errBuf.WriteString(line)
				errBuf.WriteByte('\n')
			}
			if m := whisperAutoLangRe.FindStringSubmatch(line); len(m) == 2 {
				langMu.Lock()
				if detectedLang == "" {
					detectedLang = strings.ToLower(m[1])
				}
				langMu.Unlock()
			}
			if m := whisperProgressRe.FindStringSubmatch(line); len(m) == 2 {
				if pct, err := strconv.ParseFloat(m[1], 64); err == nil && onPct != nil && time.Since(lastEmit) >= 400*time.Millisecond {
					lastEmit = time.Now()
					onPct(pct)
				}
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); scanStream(stdout, false) }()
	go func() { defer wg.Done(); scanStream(stderr, true) }()
	wg.Wait()

	if err := cmd.Wait(); err != nil {
		return detectedLang, fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	return detectedLang, nil
}

// FormatVTT renders cleaned cues back into a standard WebVTT document.
func FormatVTT(cues []subtitle.Cue) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		fmt.Fprintf(&b, "%s --> %s\n%s\n\n", formatVTTTimestamp(c.StartSec), formatVTTTimestamp(c.EndSec), c.Text)
	}
	return b.String()
}

func formatVTTTimestamp(sec float64) string {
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
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

// SortModelsByInstalled returns models keeping built-in order.
func SortModelsByInstalled(models []ModelInfo) {
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].Installed != models[j].Installed {
			return models[i].Installed
		}
		return models[i].Recommended && !models[j].Recommended
	})
}
