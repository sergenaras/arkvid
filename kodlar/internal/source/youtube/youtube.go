package youtube

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"arkvid/internal/config"
	"arkvid/internal/procutil"
	"arkvid/internal/source"
)

// Adapter implements source.Adapter for YouTube using yt-dlp and ffmpeg.
type Adapter struct {
	cfg config.Config

	capOnce          sync.Once
	supportsJSRt     bool
	detectedJSRunner string
}

// New creates a new YouTube source adapter.
func New(cfg config.Config) *Adapter {
	return &Adapter{cfg: cfg}
}

func (a *Adapter) Name() string { return "youtube" }

func (a *Adapter) CanHandle(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com",
		"youtu.be", "www.youtu.be", "youtube-nocookie.com", "www.youtube-nocookie.com":
		return true
	}
	return false
}

func (a *Adapter) detectCapabilities(ctx context.Context) {
	a.capOnce.Do(func() {
		// Check if yt-dlp supports --js-runtimes (introduced in late 2025).
		hCmd := exec.CommandContext(ctx, a.ytdlpBin(), "--help")
		procutil.HideWindow(hCmd)
		out, err := hCmd.CombinedOutput()
		if err == nil && strings.Contains(string(out), "--js-runtimes") {
			a.supportsJSRt = true
		}

		// Choose JS runtime according to config.
		switch strings.ToLower(strings.TrimSpace(a.cfg.JSRuntime)) {
		case "deno":
			if _, err := exec.LookPath("deno"); err == nil {
				a.detectedJSRunner = "deno"
			}
		case "node":
			if _, err := exec.LookPath("node"); err == nil {
				a.detectedJSRunner = "node"
			}
		case "", "auto":
			if _, err := exec.LookPath("deno"); err == nil {
				a.detectedJSRunner = "deno"
			} else if _, err := exec.LookPath("node"); err == nil {
				a.detectedJSRunner = "node"
			}
		}
	})
}

func (a *Adapter) ytdlpBin() string {
	if a.cfg.YTDLPPath != "" {
		return a.cfg.YTDLPPath
	}
	return "yt-dlp"
}

func (a *Adapter) ffmpegBin() string {
	if a.cfg.FFmpegPath != "" {
		return a.cfg.FFmpegPath
	}
	return "ffmpeg"
}

func (a *Adapter) ffprobeBin() string {
	if a.cfg.FFprobePath != "" {
		return a.cfg.FFprobePath
	}
	return "ffprobe"
}

func (a *Adapter) commonArgs(ctx context.Context, opts source.DownloadOptions) []string {
	a.detectCapabilities(ctx)
	args := []string{
		"--no-warnings",
		"--ignore-config",
		"--no-call-home",
	}
	if a.supportsJSRt && a.detectedJSRunner != "" {
		args = append(args, "--js-runtimes", a.detectedJSRunner)
	}
	cookies := opts.CookiesFromBrowser
	if cookies == "" {
		cookies = a.cfg.CookiesFromBrowser
	}
	if cookies != "" {
		args = append(args, "--cookies-from-browser", cookies)
	} else if a.cfg.CookiesFile != "" && fileExists(a.cfg.CookiesFile) {
		args = append(args, "--cookies", a.cfg.CookiesFile)
	}
	return args
}

// ytProbeJSON models the flat-playlist / single-video JSON returned by yt-dlp.
type ytProbeJSON struct {
	Type        string        `json:"_type"`
	ID          string        `json:"id"`
	Title       string        `json:"title"`
	Uploader    string        `json:"uploader"`
	Channel     string        `json:"channel"`
	WebpageURL  string        `json:"webpage_url"`
	URL         string        `json:"url"`
	Duration    float64       `json:"duration"`
	Entries     []ytProbeJSON `json:"entries"`
}

// Probe resolves a YouTube URL into one or many video items (single video, playlist, or channel).
func (a *Adapter) Probe(ctx context.Context, rawURL string, opts source.DownloadOptions) (source.ProbeResult, error) {
	args := append(a.commonArgs(ctx, opts),
		"--flat-playlist",
		"--dump-single-json",
		rawURL,
	)

	cmd := exec.CommandContext(ctx, a.ytdlpBin(), args...)
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return source.ProbeResult{}, fmt.Errorf("yt-dlp probe hatası: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	var parsed ytProbeJSON
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return source.ProbeResult{}, fmt.Errorf("probe JSON ayrıştırılamadı: %w", err)
	}

	res := source.ProbeResult{
		Source: a.Name(),
		Title:  parsed.Title,
	}

	if parsed.Type == "playlist" || len(parsed.Entries) > 0 {
		if strings.Contains(rawURL, "/@") || strings.Contains(rawURL, "/channel/") || strings.Contains(rawURL, "/c/") {
			res.JobType = "channel"
		} else {
			res.JobType = "playlist"
		}
		collectProbeItems(parsed.Entries, &res.Items)
	} else {
		res.JobType = "video"
		u := parsed.WebpageURL
		if u == "" {
			u = rawURL
		}
		if parsed.ID != "" {
			res.Items = []source.ProbeItem{{
				SourceID: parsed.ID,
				Title:    parsed.Title,
				URL:      u,
				Duration: int(parsed.Duration),
			}}
		}
	}

	if len(res.Items) == 0 {
		return res, fmt.Errorf("bu URL altında indirilebilir video bulunamadı")
	}
	return res, nil
}

func collectProbeItems(entries []ytProbeJSON, out *[]source.ProbeItem) {
	seen := map[string]struct{}{}
	for _, existing := range *out {
		seen[existing.SourceID] = struct{}{}
	}
	var walk func(list []ytProbeJSON)
	walk = func(list []ytProbeJSON) {
		for _, e := range list {
			if len(e.Entries) > 0 {
				walk(e.Entries)
				continue
			}
			if e.ID == "" {
				continue
			}
			if _, ok := seen[e.ID]; ok {
				continue
			}
			seen[e.ID] = struct{}{}
			itemURL := e.WebpageURL
			if itemURL == "" {
				if strings.HasPrefix(e.URL, "http") {
					itemURL = e.URL
				} else {
					itemURL = "https://www.youtube.com/watch?v=" + e.ID
				}
			}
			*out = append(*out, source.ProbeItem{
				SourceID: e.ID,
				Title:    e.Title,
				URL:      itemURL,
				Duration: int(e.Duration),
			})
		}
	}
	walk(entries)
}

// YTInfoJSON represents the relevant subset of yt-dlp's info.json metadata.
type YTInfoJSON struct {
	ID                string                     `json:"id"`
	Title             string                     `json:"title"`
	Description       string                     `json:"description"`
	Uploader          string                     `json:"uploader"`
	Channel           string                     `json:"channel"`
	ChannelID         string                     `json:"channel_id"`
	UploaderID        string                     `json:"uploader_id"`
	ChannelURL        string                     `json:"channel_url"`
	UploaderURL       string                     `json:"uploader_url"`
	UploadDate        string                     `json:"upload_date"`
	Duration          float64                    `json:"duration"`
	Width             int                        `json:"width"`
	Height            int                        `json:"height"`
	VCodec            string                     `json:"vcodec"`
	ACodec            string                     `json:"acodec"`
	WebpageURL        string                     `json:"webpage_url"`
	Language          string                     `json:"language"`
	Chapters          []YTChapterJSON            `json:"chapters"`
	Subtitles         map[string]json.RawMessage `json:"subtitles"`
	AutomaticCaptions map[string]json.RawMessage `json:"automatic_captions"`
}

// YTChapterJSON matches yt-dlp's chapter entries in info.json.
type YTChapterJSON struct {
	Title     string  `json:"title"`
	StartTime float64 `json:"start_time"`
	EndTime   float64 `json:"end_time"`
}

var progressLineRe = regexp.MustCompile(`\[download\]\s+(\d+(?:\.\d+)?)%(?:\s+of\s+\S+)?(?:\s+at\s+(\S+))?(?:\s+ETA\s+(\S+))?`)

// Download downloads a single YouTube video into stagingDir with universal MP4 formatting,
// metadata, thumbnail, and TR + EN + original language subtitles (manual preferred, auto fallback).
func (a *Adapter) Download(
	ctx context.Context,
	itemURL string,
	stagingDir string,
	opts source.DownloadOptions,
	onProgress func(source.ProgressEvent),
) (source.StagedVideo, error) {
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return source.StagedVideo{}, err
	}

	emit := func(ev source.ProgressEvent) {
		if onProgress != nil {
			onProgress(ev)
		}
	}

	emit(source.ProgressEvent{Stage: "probing", Percent: 2, Message: "Video metadata ve altyazılar inceleniyor..."})

	// 1. Fetch full single-video JSON to plan subtitle tracks cleanly.
	meta, rawMetaBytes, err := a.fetchMetadata(ctx, itemURL, opts)
	if err != nil {
		return source.StagedVideo{}, err
	}

	manualLangs, autoLangs := selectSubtitleLanguages(meta)

	// 2. Build yt-dlp video download command.
	maxHeight := opts.MaxHeight
	if maxHeight <= 0 {
		maxHeight = a.cfg.MaxHeight
	}
	if maxHeight <= 0 {
		maxHeight = 1080
	}
	sleepSec := opts.SleepSeconds
	if sleepSec <= 0 {
		sleepSec = a.cfg.SleepSeconds
	}

	formatExpr := fmt.Sprintf(
		"bv*[height<=%d][vcodec^=avc1]+ba[acodec^=mp4a]/b[height<=%d][ext=mp4]/bv*[height<=%d]+ba/b",
		maxHeight, maxHeight, maxHeight,
	)

	args := append(a.commonArgs(ctx, opts),
		"--no-playlist",
		"--format", formatExpr,
		"--merge-output-format", "mp4",
		"--embed-metadata",
		"--embed-chapters",
		"--write-info-json",
		"--write-thumbnail",
		"--convert-thumbnails", "jpg",
		"--continue",
		"--retries", "10",
		"--fragment-retries", "10",
		"--newline",
		"--progress",
		"-o", filepath.Join(stagingDir, "media.%(ext)s"),
	)
	if sleepSec > 0 {
		args = append(args, "--sleep-requests", strconv.Itoa(sleepSec))
	}
	if len(manualLangs) > 0 {
		args = append(args,
			"--write-subs",
			"--sub-langs", strings.Join(manualLangs, ","),
			"--sub-format", "vtt/best",
			"--convert-subs", "vtt",
		)
	}
	args = append(args, itemURL)

	emit(source.ProgressEvent{Stage: "downloading", Percent: 5, ItemTitle: meta.Title, Message: "Video indiriliyor..."})

	if err := a.runYTDLPWithProgress(ctx, args, meta.Title, emit); err != nil {
		return source.StagedVideo{}, fmt.Errorf("video indirme hatası: %w", err)
	}

	// 3. Download fallback auto-subtitles only for target languages lacking manual subs.
	autoDownloaded := map[string]bool{}
	if len(autoLangs) > 0 {
		emit(source.ProgressEvent{Stage: "postprocessing", Percent: 85, ItemTitle: meta.Title, Message: "Otomatik altyazılar indiriliyor..."})
		subArgs := append(a.commonArgs(ctx, opts),
			"--no-playlist",
			"--skip-download",
			"--write-auto-subs",
			"--sub-langs", strings.Join(autoLangs, ","),
			"--sub-format", "vtt/best",
			"--convert-subs", "vtt",
			"-o", filepath.Join(stagingDir, "autosub.%(ext)s"),
			itemURL,
		)
		// Auto-sub download is best-effort; do not fail the entire video if rate-limited.
		if err := a.runYTDLPQuiet(ctx, subArgs); err == nil {
			for _, l := range autoLangs {
				autoDownloaded[l] = true
			}
		}
	}

	emit(source.ProgressEvent{Stage: "postprocessing", Percent: 90, ItemTitle: meta.Title, Message: "Dosyalar evrensel MP4 ve arşiv formatına hazırlanıyor..."})

	// 4. Normalize video file -> video.mp4 (with faststart & optional H.264/AAC transcode).
	rawVideoPath, err := findDownloadedVideo(stagingDir)
	if err != nil {
		return source.StagedVideo{}, err
	}

	transcodeFallback := a.cfg.TranscodeFallback
	if opts.TranscodeFallback != nil {
		transcodeFallback = *opts.TranscodeFallback
	}
	finalVideoPath := filepath.Join(stagingDir, "video.mp4")
	vCodec, aCodec, width, height, err := a.ensureUniversalMP4(ctx, rawVideoPath, finalVideoPath, transcodeFallback)
	if err != nil {
		return source.StagedVideo{}, fmt.Errorf("evrensel MP4 hazırlama hatası: %w", err)
	}
	if rawVideoPath != finalVideoPath {
		_ = os.Remove(rawVideoPath)
	}

	// 5. Normalize info.json
	finalInfoPath := filepath.Join(stagingDir, "info.json")
	if infoSrc := filepath.Join(stagingDir, "media.info.json"); fileExists(infoSrc) {
		_ = os.Rename(infoSrc, finalInfoPath)
		if b, err := os.ReadFile(finalInfoPath); err == nil {
			_ = json.Unmarshal(b, &meta)
		}
	} else {
		_ = os.WriteFile(finalInfoPath, rawMetaBytes, 0o644)
	}

	// 6. Normalize thumbnail -> thumbnail.jpg
	thumbFile := normalizeThumbnail(stagingDir)

	// 7. Normalize subtitles -> subs.<lang>.vtt (manual wins over auto for same base lang)
	subs := normalizeSubtitles(stagingDir, autoDownloaded)

	// Clean any leftover temp media.* / autosub.* artifacts
	cleanupStagingLeftovers(stagingDir)

	uploader := meta.Channel
	if uploader == "" {
		uploader = meta.Uploader
	}
	if uploader == "" {
		uploader = "Bilinmeyen Kanal"
	}
	channelID := meta.ChannelID
	if channelID == "" {
		channelID = meta.UploaderID
	}
	if channelID == "" {
		channelID = "unknown"
	}
	channelURL := meta.ChannelURL
	if channelURL == "" {
		channelURL = meta.UploaderURL
	}
	origURL := meta.WebpageURL
	if origURL == "" {
		origURL = itemURL
	}
	if width == 0 {
		width = meta.Width
	}
	if height == 0 {
		height = meta.Height
	}
	if vCodec == "" {
		vCodec = meta.VCodec
	}
	if aCodec == "" {
		aCodec = meta.ACodec
	}

	chapters := make([]source.StagedChapter, 0, len(meta.Chapters))
	for _, ch := range meta.Chapters {
		chapters = append(chapters, source.StagedChapter{
			Title:    ch.Title,
			StartSec: ch.StartTime,
			EndSec:   ch.EndTime,
		})
	}

	emit(source.ProgressEvent{Stage: "postprocessing", Percent: 98, ItemTitle: meta.Title, Message: "İndirme tamamlandı, arşivleniyor..."})

	return source.StagedVideo{
		Source:        a.Name(),
		SourceID:      meta.ID,
		ChannelID:     channelID,
		UploaderName:  uploader,
		ChannelURL:    channelURL,
		Title:         meta.Title,
		Description:   meta.Description,
		UploadDate:    meta.UploadDate,
		DurationSec:   int(meta.Duration),
		Width:         width,
		Height:        height,
		VideoCodec:    vCodec,
		AudioCodec:    aCodec,
		OriginalURL:   origURL,
		Language:      normalizeLangCode(meta.Language),
		VideoFile:     "video.mp4",
		ThumbnailFile: thumbFile,
		InfoFile:      "info.json",
		Chapters:      chapters,
		Subtitles:     subs,
	}, nil
}

func (a *Adapter) fetchMetadata(ctx context.Context, itemURL string, opts source.DownloadOptions) (YTInfoJSON, []byte, error) {
	args := append(a.commonArgs(ctx, opts),
		"--no-playlist",
		"--skip-download",
		"--dump-single-json",
		itemURL,
	)
	cmd := exec.CommandContext(ctx, a.ytdlpBin(), args...)
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return YTInfoJSON{}, nil, fmt.Errorf("metadata alınamadı: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	var meta YTInfoJSON
	if err := json.Unmarshal(stdout.Bytes(), &meta); err != nil {
		return YTInfoJSON{}, nil, fmt.Errorf("metadata JSON okunamadı: %w", err)
	}
	return meta, stdout.Bytes(), nil
}

// selectSubtitleLanguages picks target languages: tr, en, and original video language.
// Manual captions are preferred; auto-generated captions are used as fallback per missing language.
func selectSubtitleLanguages(meta YTInfoJSON) (manual []string, auto []string) {
	targets := []string{"tr", "en"}
	orig := normalizeLangCode(meta.Language)
	if orig != "" && orig != "tr" && orig != "en" {
		targets = append(targets, orig)
	}

	for _, target := range targets {
		if k, ok := findMatchingLangKey(meta.Subtitles, target); ok {
			manual = append(manual, k)
			continue
		}
		if k, ok := findMatchingLangKey(meta.AutomaticCaptions, target); ok {
			auto = append(auto, k)
		}
	}
	return manual, auto
}

func findMatchingLangKey(m map[string]json.RawMessage, target string) (string, bool) {
	if len(m) == 0 {
		return "", false
	}
	if _, ok := m[target]; ok {
		return target, true
	}
	// Prefer exact regional variants like en-US, en-orig, tr-TR over arbitrary matches.
	var candidates []string
	prefix := target + "-"
	for k := range m {
		kl := strings.ToLower(k)
		if kl == target || strings.HasPrefix(kl, prefix) {
			candidates = append(candidates, k)
		}
	}
	if len(candidates) == 0 {
		return "", false
	}
	sort.Slice(candidates, func(i, j int) bool {
		// Prefer "-orig" or shortest code first
		iOrig := strings.HasSuffix(strings.ToLower(candidates[i]), "-orig")
		jOrig := strings.HasSuffix(strings.ToLower(candidates[j]), "-orig")
		if iOrig != jOrig {
			return iOrig
		}
		if len(candidates[i]) != len(candidates[j]) {
			return len(candidates[i]) < len(candidates[j])
		}
		return candidates[i] < candidates[j]
	})
	return candidates[0], true
}

func normalizeLangCode(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return ""
	}
	if idx := strings.IndexAny(code, "-_"); idx > 0 {
		return code[:idx]
	}
	return code
}

func (a *Adapter) runYTDLPWithProgress(ctx context.Context, args []string, title string, emit func(source.ProgressEvent)) error {
	cmd := exec.CommandContext(ctx, a.ytdlpBin(), args...)
	procutil.HideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	var errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)

	parseLines := func(r io.Reader, captureErr bool) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			line := sc.Text()
			if captureErr {
				if errBuf.Len() < 8192 {
					errBuf.WriteString(line)
					errBuf.WriteByte('\n')
				}
			}
			if m := progressLineRe.FindStringSubmatch(line); len(m) >= 2 {
				pct, _ := strconv.ParseFloat(m[1], 64)
				// Map download percentage into 5..82 range so probing & postprocessing remain smooth
				scaled := 5.0 + (pct * 0.77)
				ev := source.ProgressEvent{
					Stage:     "downloading",
					Percent:   scaled,
					ItemTitle: title,
					Message:   "İndiriliyor...",
				}
				if len(m) >= 3 {
					ev.Speed = m[2]
				}
				if len(m) >= 4 {
					ev.ETA = m[3]
				}
				emit(ev)
			}
		}
	}

	go parseLines(stdout, false)
	go parseLines(stderr, true)
	wg.Wait()

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	return nil
}

func (a *Adapter) runYTDLPQuiet(ctx context.Context, args []string) error {
	cmd := exec.CommandContext(ctx, a.ytdlpBin(), args...)
	procutil.HideWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

type ffprobeOutput struct {
	Streams []struct {
		CodecType string `json:"codec_type"`
		CodecName string `json:"codec_name"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
	} `json:"streams"`
}

func (a *Adapter) probeCodecs(ctx context.Context, path string) (vCodec, aCodec string, width, height int) {
	if _, err := exec.LookPath(a.ffprobeBin()); err != nil {
		return "", "", 0, 0
	}
	cmd := exec.CommandContext(ctx, a.ffprobeBin(),
		"-v", "error",
		"-print_format", "json",
		"-show_streams",
		path,
	)
	procutil.HideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", "", 0, 0
	}
	var p ffprobeOutput
	if err := json.Unmarshal(out, &p); err != nil {
		return "", "", 0, 0
	}
	for _, s := range p.Streams {
		switch s.CodecType {
		case "video":
			if vCodec == "" {
				vCodec = s.CodecName
				width = s.Width
				height = s.Height
			}
		case "audio":
			if aCodec == "" {
				aCodec = s.CodecName
			}
		}
	}
	return vCodec, aCodec, width, height
}

func (a *Adapter) ensureUniversalMP4(ctx context.Context, src, dst string, transcodeFallback bool) (vCodec, aCodec string, width, height int, err error) {
	vCodec, aCodec, width, height = a.probeCodecs(ctx, src)
	_, ffmpegErr := exec.LookPath(a.ffmpegBin())
	if ffmpegErr != nil {
		// If ffmpeg isn't installed, just move the file as-is so basic downloads still work.
		if src != dst {
			if err := os.Rename(src, dst); err != nil {
				return vCodec, aCodec, width, height, err
			}
		}
		return vCodec, aCodec, width, height, nil
	}

	isH264 := vCodec == "h264" || vCodec == ""
	isAAC := aCodec == "aac" || aCodec == ""
	isMP4 := strings.EqualFold(filepath.Ext(src), ".mp4")

	tmpOut := dst + ".tmp.mp4"
	var ffArgs []string

	if isH264 && isAAC {
		// Remux with +faststart for instant browser seeking without losing quality.
		ffArgs = []string{
			"-y", "-hide_banner", "-loglevel", "error",
			"-i", src,
			"-c", "copy",
			"-movflags", "+faststart",
			tmpOut,
		}
	} else if transcodeFallback || !isMP4 {
		// Transcode to universal H.264 (yuv420p) + AAC inside MP4 for maximum offline compatibility.
		ffArgs = []string{
			"-y", "-hide_banner", "-loglevel", "error",
			"-i", src,
			"-c:v", "libx264", "-preset", "medium", "-crf", "22", "-pix_fmt", "yuv420p",
			"-c:a", "aac", "-b:a", "128k",
			"-movflags", "+faststart",
			tmpOut,
		}
		vCodec = "h264"
		aCodec = "aac"
	} else {
		// Already MP4 and transcodeFallback disabled; copy with faststart.
		ffArgs = []string{
			"-y", "-hide_banner", "-loglevel", "error",
			"-i", src,
			"-c", "copy",
			"-movflags", "+faststart",
			tmpOut,
		}
	}

	cmd := exec.CommandContext(ctx, a.ffmpegBin(), ffArgs...)
	procutil.HideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpOut)
		return vCodec, aCodec, width, height, fmt.Errorf("ffmpeg başarısız: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	if err := os.Rename(tmpOut, dst); err != nil {
		_ = os.Remove(tmpOut)
		return vCodec, aCodec, width, height, err
	}
	// Refresh probed dimensions/codecs from final MP4
	if vc, ac, w, h := a.probeCodecs(ctx, dst); vc != "" {
		vCodec, aCodec, width, height = vc, ac, w, h
	}
	return vCodec, aCodec, width, height, nil
}

func findDownloadedVideo(dir string) (string, error) {
	videoExts := map[string]bool{".mp4": true, ".mkv": true, ".webm": true, ".mov": true, ".m4v": true}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var best string
	var bestSize int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if !videoExts[ext] {
			continue
		}
		if info, err := e.Info(); err == nil && info.Size() >= bestSize {
			bestSize = info.Size()
			best = filepath.Join(dir, e.Name())
		}
	}
	if best == "" {
		return "", fmt.Errorf("indirilen video dosyası bulunamadı (%s)", dir)
	}
	return best, nil
}

func normalizeThumbnail(dir string) string {
	candidates := []string{"media.jpg", "media.jpeg", "media.webp", "media.png"}
	for _, c := range candidates {
		src := filepath.Join(dir, c)
		if fileExists(src) {
			dstName := "thumbnail" + strings.ToLower(filepath.Ext(c))
			if dstName == "thumbnail.jpeg" {
				dstName = "thumbnail.jpg"
			}
			_ = os.Rename(src, filepath.Join(dir, dstName))
			return dstName
		}
	}
	return ""
}

func normalizeSubtitles(dir string, autoDownloaded map[string]bool) []source.StagedSubtitle {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	type subEntry struct {
		lang   string
		isAuto bool
		src    string
	}
	chosen := map[string]subEntry{}

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".vtt") {
			continue
		}
		name := e.Name()
		var lang string
		var isAuto bool
		switch {
		case strings.HasPrefix(name, "media."):
			rest := strings.TrimPrefix(name, "media.")
			lang = strings.TrimSuffix(rest, ".vtt")
			isAuto = false
		case strings.HasPrefix(name, "autosub."):
			rest := strings.TrimPrefix(name, "autosub.")
			lang = strings.TrimSuffix(rest, ".vtt")
			isAuto = true
		default:
			continue
		}
		baseLang := normalizeLangCode(lang)
		if baseLang == "" {
			continue
		}
		if existing, ok := chosen[baseLang]; ok && !existing.isAuto && isAuto {
			// Manual subtitle always wins over auto subtitle for the same base language.
			continue
		}
		chosen[baseLang] = subEntry{
			lang:   baseLang,
			isAuto: isAuto || autoDownloaded[lang],
			src:    filepath.Join(dir, name),
		}
	}

	var result []source.StagedSubtitle
	for baseLang, item := range chosen {
		dstName := fmt.Sprintf("subs.%s.vtt", baseLang)
		if item.isAuto {
			dstName = fmt.Sprintf("subs.%s.auto.vtt", baseLang)
		}
		dst := filepath.Join(dir, dstName)
		if err := os.Rename(item.src, dst); err == nil {
			result = append(result, source.StagedSubtitle{
				Lang:     baseLang,
				IsAuto:   item.isAuto,
				FilePath: dstName,
			})
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Lang < result[j].Lang
	})
	return result
}

func cleanupStagingLeftovers(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, "media.") || strings.HasPrefix(name, "autosub.") || strings.HasSuffix(name, ".part") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}
