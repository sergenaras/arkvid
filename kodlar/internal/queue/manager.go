package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"arkvid/internal/archive"
	"arkvid/internal/config"
	"arkvid/internal/db"
	"arkvid/internal/source"
)

// Event is pushed over SSE to connected web clients whenever queue or archive state changes.
type Event struct {
	Type    string          `json:"type"` // "job_update", "video_added", "log"
	Job     *db.DownloadJob `json:"job,omitempty"`
	VideoID int64           `json:"video_id,omitempty"`
	Message string          `json:"message,omitempty"`
	Time    time.Time       `json:"time"`
}

// Manager manages the persistent SQLite download queue, worker goroutine, and SSE subscribers.
type Manager struct {
	cfg      config.Config
	store    *db.Store
	archiver *archive.Manager
	registry *source.Registry

	wakeup chan struct{}

	mu           sync.Mutex
	activeJobID  int64
	activeCancel context.CancelFunc
	subs         map[chan Event]struct{}
}

// NewManager creates a new queue manager.
func NewManager(cfg config.Config, store *db.Store, archiver *archive.Manager, registry *source.Registry) *Manager {
	return &Manager{
		cfg:      cfg,
		store:    store,
		archiver: archiver,
		registry: registry,
		wakeup:   make(chan struct{}, 1),
		subs:     make(map[chan Event]struct{}),
	}
}

// Subscribe registers a channel to receive live queue/archive events.
func (m *Manager) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	unsub := func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}
	return ch, unsub
}

func (m *Manager) broadcast(ev Event) {
	ev.Time = time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.subs {
		select {
		case ch <- ev:
		default:
			// Drop oldest/slow subscriber event to prevent blocking downloads
		}
	}
}

func (m *Manager) signal() {
	select {
	case m.wakeup <- struct{}{}:
	default:
	}
}

// Enqueue validates a URL against the adapter registry and adds a persistent job to SQLite.
func (m *Manager) Enqueue(ctx context.Context, rawURL string, opts source.DownloadOptions) (db.DownloadJob, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return db.DownloadJob{}, fmt.Errorf("URL boş olamaz")
	}
	adapter, err := m.registry.Match(rawURL)
	if err != nil {
		return db.DownloadJob{}, err
	}
	optBytes, _ := json.Marshal(opts)
	job, err := m.store.CreateJob(ctx, db.DownloadJob{
		URL:         rawURL,
		Source:      adapter.Name(),
		JobType:     "auto",
		Status:      "queued",
		OptionsJSON: string(optBytes),
	})
	if err != nil {
		return db.DownloadJob{}, err
	}
	m.broadcast(Event{Type: "job_update", Job: &job, Message: "Kuyruğa eklendi"})
	m.signal()
	return job, nil
}

// Retry moves a failed or cancelled job back into queued state.
func (m *Manager) Retry(ctx context.Context, jobID int64) (db.DownloadJob, error) {
	job, err := m.store.GetJob(ctx, jobID)
	if err != nil {
		return job, err
	}
	job.Status = "queued"
	job.ErrorMsg = ""
	job.ProgressPct = 0
	job.Speed = ""
	job.ETA = ""
	if err := m.store.UpdateJob(ctx, job); err != nil {
		return job, err
	}
	m.broadcast(Event{Type: "job_update", Job: &job, Message: "Yeniden kuyruğa alındı"})
	m.signal()
	return job, nil
}

// CancelOrDelete cancels an active job or deletes an inactive job.
func (m *Manager) CancelOrDelete(ctx context.Context, jobID int64) error {
	m.mu.Lock()
	if m.activeJobID == jobID && m.activeCancel != nil {
		m.activeCancel()
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	return m.store.DeleteJob(ctx, jobID)
}

// Start launches the background worker loop until ctx is cancelled.
func (m *Manager) Start(ctx context.Context) {
	_, _ = m.store.RequeueInterruptedJobs(ctx)
	go m.workerLoop(ctx)
	m.signal()
}

func (m *Manager) workerLoop(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		job, err := m.store.NextQueuedJob(ctx)
		if err == nil && job != nil {
			m.processJob(ctx, *job)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-m.wakeup:
		case <-ticker.C:
		}
	}
}

// RunOneShot executes a single URL download synchronously (used by `arkvid add`).
func (m *Manager) RunOneShot(ctx context.Context, rawURL string, opts source.DownloadOptions, onEvent func(Event)) (db.DownloadJob, error) {
	job, err := m.Enqueue(ctx, rawURL, opts)
	if err != nil {
		return job, err
	}
	var unsub func()
	if onEvent != nil {
		ch, u := m.Subscribe()
		unsub = u
		done := make(chan struct{})
		go func() {
			defer close(done)
			for ev := range ch {
				onEvent(ev)
			}
		}()
		defer func() {
			unsub()
		}()
		// Actually process inline using a local callback wrapper so events are ordered synchronously.
		_ = done
	}
	final := m.processJob(ctx, job)
	if final.Status == "failed" {
		return final, fmt.Errorf("%s", final.ErrorMsg)
	}
	return final, nil
}

func (m *Manager) processJob(parentCtx context.Context, job db.DownloadJob) db.DownloadJob {
	jobCtx, cancel := context.WithCancel(parentCtx)
	m.mu.Lock()
	m.activeJobID = job.ID
	m.activeCancel = cancel
	m.mu.Unlock()

	defer func() {
		cancel()
		m.mu.Lock()
		if m.activeJobID == job.ID {
			m.activeJobID = 0
			m.activeCancel = nil
		}
		m.mu.Unlock()
	}()

	var opts source.DownloadOptions
	_ = json.Unmarshal([]byte(job.OptionsJSON), &opts)

	updateAndEmit := func(msg string) {
		_ = m.store.UpdateJob(parentCtx, job)
		cp := job
		m.broadcast(Event{Type: "job_update", Job: &cp, Message: msg})
	}

	adapter, err := m.registry.Match(job.URL)
	if err != nil {
		job.Status = "failed"
		job.ErrorMsg = err.Error()
		updateAndEmit(job.ErrorMsg)
		return job
	}

	job.Status = "probing"
	job.ProgressPct = 1
	job.CurrentItem = "URL inceleniyor..."
	updateAndEmit("URL inceleniyor...")

	probe, err := adapter.Probe(jobCtx, job.URL, opts)
	if err != nil {
		if jobCtx.Err() != nil {
			job.Status = "cancelled"
			job.ErrorMsg = "İptal edildi"
		} else {
			job.Status = "failed"
			job.ErrorMsg = err.Error()
		}
		updateAndEmit(job.ErrorMsg)
		return job
	}

	job.JobType = probe.JobType
	if probe.Title != "" {
		job.Title = probe.Title
	}
	job.TotalItems = len(probe.Items)
	job.CompletedItems = 0
	job.Status = "downloading"
	updateAndEmit(fmt.Sprintf("%d video bulundu", len(probe.Items)))

	var itemErrors []string
	var lastEmit time.Time

	for idx, item := range probe.Items {
		if jobCtx.Err() != nil {
			job.Status = "cancelled"
			job.ErrorMsg = "Kullanıcı tarafından iptal edildi"
			updateAndEmit(job.ErrorMsg)
			return job
		}

		// Deduplication check: skip already archived videos instantly.
		if exists, err := m.store.HasVideo(jobCtx, adapter.Name(), item.SourceID); err == nil && exists {
			job.CompletedItems++
			job.CurrentItem = fmt.Sprintf("Zaten arşivde (atlandı): %s", item.Title)
			job.ProgressPct = float64(job.CompletedItems) / float64(job.TotalItems) * 100
			updateAndEmit(job.CurrentItem)
			continue
		}

		job.CurrentItem = item.Title
		if job.CurrentItem == "" {
			job.CurrentItem = item.SourceID
		}
		updateAndEmit(fmt.Sprintf("[%d/%d] İndiriliyor: %s", idx+1, job.TotalItems, job.CurrentItem))

		stagingDir := filepath.Join(m.cfg.StagingDir(), fmt.Sprintf("job-%d-%s", job.ID, item.SourceID))
		_ = os.RemoveAll(stagingDir)

		staged, err := adapter.Download(jobCtx, item.URL, stagingDir, opts, func(ev source.ProgressEvent) {
			// Compute overall job percentage across multi-item playlists/channels
			basePct := float64(idx) / float64(job.TotalItems) * 100
			itemSlice := (ev.Percent / 100.0) * (100.0 / float64(job.TotalItems))
			job.ProgressPct = basePct + itemSlice
			if ev.Speed != "" {
				job.Speed = ev.Speed
			}
			if ev.ETA != "" {
				job.ETA = ev.ETA
			}
			if ev.Stage == "postprocessing" {
				job.Status = "postprocessing"
			} else if ev.Stage == "downloading" {
				job.Status = "downloading"
			}
			if ev.ItemTitle != "" {
				job.CurrentItem = ev.ItemTitle
			}
			// Throttle DB writes/SSE updates to at most every 400ms
			if time.Since(lastEmit) >= 400*time.Millisecond {
				lastEmit = time.Now()
				updateAndEmit(ev.Message)
			}
		})

		if err != nil {
			_ = os.RemoveAll(stagingDir)
			if jobCtx.Err() != nil {
				job.Status = "cancelled"
				job.ErrorMsg = "İptal edildi"
				updateAndEmit(job.ErrorMsg)
				return job
			}
			itemErrors = append(itemErrors, fmt.Sprintf("%s: %v", item.SourceID, err))
			job.ErrorMsg = strings.Join(itemErrors, " | ")
			updateAndEmit("Öğe hatası: " + err.Error())
			continue
		}

		job.Status = "postprocessing"
		job.CurrentItem = "Arşivleniyor & SHA-256 hesaplanıyor: " + staged.Title
		updateAndEmit(job.CurrentItem)

		vidID, _, err := m.archiver.CommitStaged(parentCtx, stagingDir, staged)
		if err != nil {
			_ = os.RemoveAll(stagingDir)
			itemErrors = append(itemErrors, fmt.Sprintf("%s commit: %v", item.SourceID, err))
			job.ErrorMsg = strings.Join(itemErrors, " | ")
			updateAndEmit("Arşivleme hatası: " + err.Error())
			continue
		}

		job.CompletedItems++
		job.ProgressPct = float64(job.CompletedItems) / float64(job.TotalItems) * 100
		job.Speed = ""
		job.ETA = ""
		if job.Title == "" {
			job.Title = staged.Title
		}
		updateAndEmit("Arşivlendi: " + staged.Title)
		m.broadcast(Event{Type: "video_added", VideoID: vidID, Message: staged.Title})

		// Polite pause between items in a playlist/channel to reduce bot-detection risk.
		if idx < len(probe.Items)-1 {
			sleepSec := opts.SleepSeconds
			if sleepSec <= 0 {
				sleepSec = m.cfg.SleepSeconds
			}
			if sleepSec > 0 {
				select {
				case <-jobCtx.Done():
				case <-time.After(time.Duration(sleepSec) * time.Second):
				}
			}
		}
	}

	if len(itemErrors) > 0 && job.CompletedItems == 0 {
		job.Status = "failed"
		job.ErrorMsg = strings.Join(itemErrors, " | ")
	} else {
		job.Status = "completed"
		job.ProgressPct = 100
		job.Speed = ""
		job.ETA = ""
		if len(itemErrors) > 0 {
			job.ErrorMsg = fmt.Sprintf("%d/%d tamamlandı. Hatalar: %s", job.CompletedItems, job.TotalItems, strings.Join(itemErrors, " | "))
		}
	}
	updateAndEmit("İş tamamlandı")
	return job
}
