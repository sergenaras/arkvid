package source

import (
	"context"
	"fmt"
	"strings"
)

// ProgressEvent reports real-time download/processing status for an item.
type ProgressEvent struct {
	Stage       string  // "probing", "downloading", "postprocessing"
	Percent     float64 // 0..100
	Speed       string
	ETA         string
	Message     string
	ItemTitle   string
	ItemIndex   int
	TotalItems  int
}

// ProbeItem is a single video discovered during a URL probe (video, playlist, or channel).
type ProbeItem struct {
	SourceID string
	Title    string
	URL      string
	Duration int
}

// ProbeResult describes what a given URL resolves to.
type ProbeResult struct {
	Source  string
	JobType string // "video", "playlist", "channel"
	Title   string
	Items   []ProbeItem
}

// DownloadOptions configures per-job overrides for a download.
type DownloadOptions struct {
	MaxHeight          int    `json:"max_height,omitempty"`
	CookiesFromBrowser string `json:"cookies_from_browser,omitempty"`
	SleepSeconds       int    `json:"sleep_seconds,omitempty"`
	TranscodeFallback  *bool  `json:"transcode_fallback,omitempty"`
}

// StagedVideo describes normalized files produced in a staging directory by an adapter.
type StagedVideo struct {
	Source        string
	SourceID      string
	ChannelID     string
	UploaderName  string
	ChannelURL    string
	Title         string
	Description   string
	UploadDate    string // YYYYMMDD
	DurationSec   int
	Width         int
	Height        int
	VideoCodec    string
	AudioCodec    string
	OriginalURL   string
	Language      string
	VideoFile     string // e.g. "video.mp4"
	ThumbnailFile string // e.g. "thumbnail.jpg"
	InfoFile      string // e.g. "info.json"
	Chapters      []StagedChapter
	Subtitles     []StagedSubtitle
}

// StagedChapter represents a chapter extracted from source metadata.
type StagedChapter struct {
	Title    string
	StartSec float64
	EndSec   float64
}

// StagedSubtitle represents a downloaded WebVTT subtitle file inside stagingDir.
type StagedSubtitle struct {
	Lang     string
	IsAuto   bool
	FilePath string // relative filename inside stagingDir, e.g. "subs.tr.vtt"
}

// Adapter defines the contract for a video platform source (YouTube first, extensible to others).
type Adapter interface {
	Name() string
	CanHandle(rawURL string) bool
	Probe(ctx context.Context, rawURL string, opts DownloadOptions) (ProbeResult, error)
	Download(ctx context.Context, itemURL string, stagingDir string, opts DownloadOptions, onProgress func(ProgressEvent)) (StagedVideo, error)
}

// Registry routes URLs to the first matching SourceAdapter.
type Registry struct {
	adapters []Adapter
}

// NewRegistry creates a registry with the given adapters in priority order.
func NewRegistry(adapters ...Adapter) *Registry {
	return &Registry{adapters: adapters}
}

// Match returns the adapter that handles rawURL.
func (r *Registry) Match(rawURL string) (Adapter, error) {
	u := strings.TrimSpace(rawURL)
	for _, a := range r.adapters {
		if a.CanHandle(u) {
			return a, nil
		}
	}
	return nil, fmt.Errorf("bu URL için desteklenen kaynak adaptörü bulunamadı: %s", u)
}
