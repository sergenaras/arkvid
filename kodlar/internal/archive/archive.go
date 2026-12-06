package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"arkvid/internal/config"
	"arkvid/internal/db"
	"arkvid/internal/integrity"
	"arkvid/internal/source"
	"arkvid/internal/source/youtube"
	"arkvid/internal/subtitle"
)

// Manager orchestrates durable disk layout, SHA-256 checksums, SQLite indexing, and filesystem reindexing.
type Manager struct {
	cfg   config.Config
	store *db.Store
}

// NewManager creates an archive manager bound to cfg and store.
func NewManager(cfg config.Config, store *db.Store) *Manager {
	return &Manager{cfg: cfg, store: store}
}

// CommitStaged moves downloaded files from stagingDir into their permanent archive folder,
// writes SHA256SUMS, parses WebVTT subtitles into FTS5 cues, and commits to SQLite.
func (m *Manager) CommitStaged(ctx context.Context, stagingDir string, staged source.StagedVideo) (int64, string, error) {
	relDir := BuildRelativeDir(staged.Source, staged.UploaderName, staged.ChannelID, staged.UploadDate, staged.Title, staged.SourceID)
	absDir := filepath.Join(m.cfg.ArchiveDir, relDir)

	if err := os.MkdirAll(filepath.Dir(absDir), 0o755); err != nil {
		return 0, "", fmt.Errorf("create parent archive dir: %w", err)
	}
	// If re-archiving the same video, replace the previous folder cleanly.
	if _, err := os.Stat(absDir); err == nil {
		if err := os.RemoveAll(absDir); err != nil {
			return 0, "", fmt.Errorf("replace existing video dir: %w", err)
		}
	}
	if err := moveDir(stagingDir, absDir); err != nil {
		return 0, "", fmt.Errorf("move staged dir to archive: %w", err)
	}

	// Compute SHA-256 digests and write standard SHA256SUMS manifest.
	digests, err := integrity.ComputeDir(absDir)
	if err != nil {
		return 0, "", fmt.Errorf("compute sha256: %w", err)
	}
	if err := integrity.WriteSums(absDir, digests); err != nil {
		return 0, "", fmt.Errorf("write SHA256SUMS: %w", err)
	}

	var totalSize int64
	checksums := make([]db.FileChecksum, 0, len(digests))
	now := time.Now().UTC()
	for _, d := range digests {
		totalSize += d.SizeBytes
		checksums = append(checksums, db.FileChecksum{
			RelPath:    d.RelPath,
			SHA256:     d.SHA256,
			SizeBytes:  d.SizeBytes,
			VerifiedAt: &now,
			Status:     "ok",
		})
	}

	// Parse subtitles into searchable cues.
	var dbSubs []db.Subtitle
	var dbCues []db.SubtitleCue
	for _, sub := range staged.Subtitles {
		dbSubs = append(dbSubs, db.Subtitle{
			Lang:     sub.Lang,
			Label:    subtitle.LanguageLabel(sub.Lang, sub.IsAuto),
			IsAuto:   sub.IsAuto,
			Format:   "vtt",
			FilePath: sub.FilePath,
		})
		cues, err := subtitle.ParseVTTFile(filepath.Join(absDir, sub.FilePath))
		if err == nil {
			for _, c := range cues {
				dbCues = append(dbCues, db.SubtitleCue{
					Lang:     sub.Lang,
					StartSec: c.StartSec,
					EndSec:   c.EndSec,
					Text:     c.Text,
				})
			}
		}
	}

	dbChapters := make([]db.Chapter, 0, len(staged.Chapters))
	for i, ch := range staged.Chapters {
		dbChapters = append(dbChapters, db.Chapter{
			Idx:      i,
			Title:    ch.Title,
			StartSec: ch.StartSec,
			EndSec:   ch.EndSec,
		})
	}

	var ch *db.Channel
	if staged.ChannelID != "" {
		ch = &db.Channel{
			Source:    staged.Source,
			ChannelID: staged.ChannelID,
			Name:      staged.UploaderName,
			URL:       staged.ChannelURL,
		}
	}

	vidID, err := m.store.UpsertVideo(ctx, db.UpsertVideoInput{
		Channel: ch,
		Video: db.Video{
			Source:          staged.Source,
			SourceID:        staged.SourceID,
			UploaderName:    staged.UploaderName,
			Title:           staged.Title,
			Description:     staged.Description,
			UploadDate:      staged.UploadDate,
			DurationSec:     staged.DurationSec,
			Width:           staged.Width,
			Height:          staged.Height,
			VideoCodec:      staged.VideoCodec,
			AudioCodec:      staged.AudioCodec,
			FilesizeBytes:   totalSize,
			DirPath:         filepath.ToSlash(relDir),
			VideoFile:       staged.VideoFile,
			ThumbnailFile:   staged.ThumbnailFile,
			InfoFile:        staged.InfoFile,
			OriginalURL:     staged.OriginalURL,
			Language:        staged.Language,
			ArchivedAt:      now,
			IntegrityStatus: "ok",
			LastVerifiedAt:  &now,
		},
		Chapters:  dbChapters,
		Subtitles: dbSubs,
		Cues:      dbCues,
		Checksums: checksums,
	})
	if err != nil {
		return 0, "", fmt.Errorf("upsert sqlite: %w", err)
	}

	// Also append to yt-dlp-archive.txt for human-readable / CLI deduplication resilience.
	_ = appendArchiveLog(m.cfg.YTDLPArchivePath(), staged.Source, staged.SourceID)

	return vidID, relDir, nil
}

// VideoVerifyReport summarizes SHA-256 verification for a single archived video.
type VideoVerifyReport struct {
	VideoID   int64                        `json:"video_id"`
	SourceID  string                       `json:"source_id"`
	Title     string                       `json:"title"`
	DirPath   string                       `json:"dir_path"`
	Status    string                       `json:"status"`
	Files     []integrity.FileVerifyResult `json:"files"`
}

// VerifySummary aggregates verification across multiple videos.
type VerifySummary struct {
	CheckedVideos   int                 `json:"checked_videos"`
	OKVideos        int                 `json:"ok_videos"`
	CorruptedVideos int                 `json:"corrupted_videos"`
	MissingVideos   int                 `json:"missing_videos"`
	VerifiedAt      time.Time           `json:"verified_at"`
	Reports         []VideoVerifyReport `json:"reports"`
}

// VerifyVideo checks all archived files for a single video against SHA-256 records.
func (m *Manager) VerifyVideo(ctx context.Context, videoID int64) (VideoVerifyReport, error) {
	detail, err := m.store.GetVideoByID(ctx, videoID)
	if err != nil {
		return VideoVerifyReport{}, err
	}
	return m.verifyDetail(ctx, detail)
}

// VerifyAll checks every archived video in the database and updates integrity statuses.
func (m *Manager) VerifyAll(ctx context.Context) (VerifySummary, error) {
	videos, err := m.store.ListVideos(ctx, db.ListVideosFilter{Limit: 1_000_000})
	if err != nil {
		return VerifySummary{}, err
	}

	summary := VerifySummary{
		VerifiedAt: time.Now().UTC(),
		Reports:    make([]VideoVerifyReport, 0, len(videos)),
	}

	for _, v := range videos {
		detail, err := m.store.GetVideoByID(ctx, v.ID)
		if err != nil {
			continue
		}
		rep, err := m.verifyDetail(ctx, detail)
		if err != nil {
			return summary, err
		}
		summary.CheckedVideos++
		switch rep.Status {
		case "ok":
			summary.OKVideos++
		case "corrupted":
			summary.CorruptedVideos++
		default:
			summary.MissingVideos++
		}
		summary.Reports = append(summary.Reports, rep)
	}
	return summary, nil
}

func (m *Manager) verifyDetail(ctx context.Context, detail *db.VideoDetail) (VideoVerifyReport, error) {
	absDir := filepath.Join(m.cfg.ArchiveDir, filepath.FromSlash(detail.Video.DirPath))
	expected := make([]integrity.FileDigest, 0, len(detail.Checksums))
	for _, cs := range detail.Checksums {
		expected = append(expected, integrity.FileDigest{
			RelPath:   cs.RelPath,
			SHA256:    cs.SHA256,
			SizeBytes: cs.SizeBytes,
		})
	}
	if len(expected) == 0 {
		if sums, err := integrity.ReadSums(absDir); err == nil {
			expected = sums
		}
	}

	results, overall := integrity.VerifyExpected(absDir, expected)
	updated := make([]db.FileChecksum, 0, len(results))
	for _, r := range results {
		updated = append(updated, db.FileChecksum{
			RelPath: r.RelPath,
			Status:  r.Status,
		})
	}
	if err := m.store.UpdateIntegrityResult(ctx, detail.Video.ID, overall, updated); err != nil {
		return VideoVerifyReport{}, err
	}

	return VideoVerifyReport{
		VideoID:  detail.Video.ID,
		SourceID: detail.Video.SourceID,
		Title:    detail.Video.Title,
		DirPath:  detail.Video.DirPath,
		Status:   overall,
		Files:    results,
	}, nil
}

// DeleteVideo permanently removes a video's folder on disk, cleans its entry from
// yt-dlp-archive.txt, prunes empty parent folders, and deletes all DB & FTS5 rows.
func (m *Manager) DeleteVideo(ctx context.Context, videoID int64) error {
	detail, err := m.store.GetVideoByID(ctx, videoID)
	if err != nil {
		return err
	}

	absRoot, err := filepath.Abs(m.cfg.ArchiveDir)
	if err != nil {
		return err
	}
	absDir, err := filepath.Abs(filepath.Join(absRoot, filepath.FromSlash(detail.Video.DirPath)))
	if err != nil {
		return err
	}
	if !strings.HasPrefix(absDir, absRoot+string(filepath.Separator)) {
		return fmt.Errorf("geçersiz arşiv klasörü yolu")
	}

	if err := os.RemoveAll(absDir); err != nil {
		return fmt.Errorf("video dosyaları diskten silinemedi: %w", err)
	}

	// Prune empty year and channel directories cleanly without ever touching archive root.
	parent := filepath.Dir(absDir)
	for i := 0; i < 2; i++ {
		if parent == absRoot || !strings.HasPrefix(parent, absRoot+string(filepath.Separator)) {
			break
		}
		if err := os.Remove(parent); err != nil {
			break // non-empty directory
		}
		parent = filepath.Dir(parent)
	}

	_ = removeFromArchiveLog(m.cfg.YTDLPArchivePath(), detail.Video.Source, detail.Video.SourceID)

	return m.store.DeleteVideo(ctx, videoID)
}

func removeFromArchiveLog(path, sourceName, sourceID string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	target := strings.TrimSpace(sourceName + " " + sourceID)
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == target {
			continue
		}
		kept = append(kept, line)
	}
	return os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o644)
}

// MetadataPatch defines editable fields for an archived video.
type MetadataPatch struct {
	Title        string `json:"title"`
	UploaderName string `json:"uploader_name"`
	Description  string `json:"description"`
	UploadDate   string `json:"upload_date"`
	Language     string `json:"language"`
}

// UpdateVideoMetadata updates title/description/uploader/date/language in SQLite,
// persists them into info.json on disk, and refreshes ONLY info.json's SHA-256 entry
// (so multi-GB video files are never re-hashed during a metadata edit).
func (m *Manager) UpdateVideoMetadata(ctx context.Context, videoID int64, patch MetadataPatch) (*db.VideoDetail, error) {
	detail, err := m.store.GetVideoByID(ctx, videoID)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(patch.Title)
	if title == "" {
		return nil, fmt.Errorf("video başlığı boş olamaz")
	}
	uploader := strings.TrimSpace(patch.UploaderName)
	if uploader == "" {
		uploader = detail.Video.UploaderName
	}
	uploadDate := strings.TrimSpace(patch.UploadDate)
	if uploadDate == "" {
		uploadDate = detail.Video.UploadDate
	}
	lang := strings.TrimSpace(patch.Language)

	// 1. Update info.json on disk while preserving all other original fields.
	absDir := filepath.Join(m.cfg.ArchiveDir, filepath.FromSlash(detail.Video.DirPath))
	infoFile := detail.Video.InfoFile
	if infoFile == "" {
		infoFile = "info.json"
	}
	infoPath := filepath.Join(absDir, infoFile)

	rawMap := map[string]any{}
	if b, err := os.ReadFile(infoPath); err == nil {
		_ = json.Unmarshal(b, &rawMap)
	}
	rawMap["title"] = title
	rawMap["description"] = patch.Description
	rawMap["channel"] = uploader
	rawMap["uploader"] = uploader
	rawMap["upload_date"] = uploadDate
	rawMap["language"] = lang

	encoded, err := json.MarshalIndent(rawMap, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode info.json: %w", err)
	}
	tmpPath := infoPath + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0o644); err != nil {
		return nil, fmt.Errorf("write info.json: %w", err)
	}
	if err := os.Rename(tmpPath, infoPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("commit info.json: %w", err)
	}

	// 2. Refresh single file hash in SHA256SUMS and file_checksums.
	if err := m.refreshSingleChecksum(ctx, videoID, absDir, infoFile); err != nil {
		return nil, err
	}

	// 3. Update SQLite (automatically updates videos_fts via trigger).
	if err := m.store.UpdateVideoMetadata(ctx, videoID, title, uploader, patch.Description, uploadDate, lang); err != nil {
		return nil, err
	}
	return m.store.GetVideoByID(ctx, videoID)
}

var safeLangRe = regexp.MustCompile(`^[a-z0-9-]{2,12}$`)

// SaveSubtitle stores a user-supplied VTT or SRT transcript inside the video folder,
// refreshes SHA256SUMS for that file, and indexes all timestamped cues into SQLite FTS5.
func (m *Manager) SaveSubtitle(ctx context.Context, videoID int64, lang, label, rawContent string) (*db.VideoDetail, int, error) {
	detail, err := m.store.GetVideoByID(ctx, videoID)
	if err != nil {
		return nil, 0, err
	}

	lang = strings.ToLower(strings.TrimSpace(lang))
	if !safeLangRe.MatchString(lang) {
		return nil, 0, fmt.Errorf("geçersiz dil kodu (örn. tr, en, de)")
	}
	if strings.TrimSpace(rawContent) == "" {
		return nil, 0, fmt.Errorf("altyazı içeriği boş olamaz")
	}

	vttContent := subtitle.EnsureVTT(rawContent)
	parsedCues, err := subtitle.ParseVTT(strings.NewReader(vttContent))
	if err != nil {
		return nil, 0, fmt.Errorf("altyazı ayrıştırılamadı: %w", err)
	}
	if len(parsedCues) == 0 {
		return nil, 0, fmt.Errorf("geçerli zaman damgalı altyazı satırı bulunamadı (.vtt veya .srt biçimi bekleniyor)")
	}

	absDir := filepath.Join(m.cfg.ArchiveDir, filepath.FromSlash(detail.Video.DirPath))
	subFileName := fmt.Sprintf("subs.%s.vtt", lang)
	subPath := filepath.Join(absDir, subFileName)
	tmpPath := subPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(vttContent), 0o644); err != nil {
		return nil, 0, fmt.Errorf("write subtitle: %w", err)
	}
	if err := os.Rename(tmpPath, subPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, 0, fmt.Errorf("commit subtitle: %w", err)
	}

	if err := m.refreshSingleChecksum(ctx, videoID, absDir, subFileName); err != nil {
		return nil, 0, err
	}

	label = strings.TrimSpace(label)
	if label == "" {
		label = subtitle.LanguageLabel(lang, false)
	}
	dbCues := make([]db.SubtitleCue, 0, len(parsedCues))
	for _, c := range parsedCues {
		dbCues = append(dbCues, db.SubtitleCue{
			Lang:     lang,
			StartSec: c.StartSec,
			EndSec:   c.EndSec,
			Text:     c.Text,
		})
	}
	err = m.store.UpsertVideoSubtitle(ctx, videoID, db.Subtitle{
		Lang:     lang,
		Label:    label,
		IsAuto:   false,
		Format:   "vtt",
		FilePath: subFileName,
	}, dbCues)
	if err != nil {
		return nil, 0, err
	}

	updated, err := m.store.GetVideoByID(ctx, videoID)
	return updated, len(dbCues), err
}

func (m *Manager) refreshSingleChecksum(ctx context.Context, videoID int64, absDir, relFile string) error {
	sum, size, err := integrity.HashFile(filepath.Join(absDir, relFile))
	if err != nil {
		return fmt.Errorf("hash %s: %w", relFile, err)
	}

	digests, err := integrity.ReadSums(absDir)
	if err != nil {
		digests = nil
	}
	updated := false
	for i := range digests {
		if digests[i].RelPath == relFile {
			digests[i].SHA256 = sum
			digests[i].SizeBytes = size
			updated = true
			break
		}
	}
	if !updated {
		digests = append(digests, integrity.FileDigest{
			RelPath:   relFile,
			SHA256:    sum,
			SizeBytes: size,
		})
	}
	sort.Slice(digests, func(i, j int) bool {
		return digests[i].RelPath < digests[j].RelPath
	})
	if err := integrity.WriteSums(absDir, digests); err != nil {
		return fmt.Errorf("update SHA256SUMS: %w", err)
	}

	return m.store.UpsertFileChecksum(ctx, videoID, db.FileChecksum{
		RelPath:   relFile,
		SHA256:    sum,
		SizeBytes: size,
		Status:    "ok",
	})
}

// ReindexResult summarizes a full filesystem-to-SQLite rebuild.
type ReindexResult struct {
	IndexedVideos int      `json:"indexed_videos"`
	Errors        []string `json:"errors,omitempty"`
}

// Reindex rebuilds archive.db and FTS5 indexes purely from files on disk (info.json, *.vtt, SHA256SUMS).
func (m *Manager) Reindex(ctx context.Context) (ReindexResult, error) {
	// Preserve existing watch progress across reindex so user resume points are not lost.
	type watchSnap struct {
		pos         float64
		watched     bool
		lastWatched *time.Time
	}
	savedWatch := map[string]watchSnap{}
	if existing, err := m.store.ListVideos(ctx, db.ListVideosFilter{Limit: 1_000_000}); err == nil {
		for _, v := range existing {
			if v.WatchPositionSec > 0 || v.Watched || v.LastWatchedAt != nil {
				savedWatch[v.Source+":"+v.SourceID] = watchSnap{
					pos:         v.WatchPositionSec,
					watched:     v.Watched,
					lastWatched: v.LastWatchedAt,
				}
			}
		}
	}

	if err := m.store.ResetArchiveTables(ctx); err != nil {
		return ReindexResult{}, err
	}

	var res ReindexResult
	var infoPaths []string

	err := filepath.WalkDir(m.cfg.ArchiveDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "_staging" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "info.json" {
			infoPaths = append(infoPaths, path)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	sort.Strings(infoPaths)

	for _, infoPath := range infoPaths {
		if err := m.indexVideoDir(ctx, filepath.Dir(infoPath)); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", filepath.Dir(infoPath), err))
			continue
		}
		res.IndexedVideos++
	}

	for key, snap := range savedWatch {
		parts := strings.SplitN(key, ":", 2)
		if len(parts) == 2 {
			_ = m.store.UpdateWatchProgressBySource(ctx, parts[0], parts[1], snap.pos, snap.watched, snap.lastWatched)
		}
	}
	return res, nil
}

func (m *Manager) indexVideoDir(ctx context.Context, absDir string) error {
	raw, err := os.ReadFile(filepath.Join(absDir, "info.json"))
	if err != nil {
		return err
	}
	var meta youtube.YTInfoJSON
	if err := json.Unmarshal(raw, &meta); err != nil {
		return err
	}
	if meta.ID == "" {
		return fmt.Errorf("info.json içinde video ID bulunamadı")
	}

	relDir, err := filepath.Rel(m.cfg.ArchiveDir, absDir)
	if err != nil {
		return err
	}
	relSlash := filepath.ToSlash(relDir)
	sourceName := "youtube"
	if parts := strings.SplitN(relSlash, "/", 2); len(parts) > 0 && parts[0] != "" && parts[0] != "." {
		sourceName = parts[0]
	}

	// Discover video, thumbnail, and subtitle files inside absDir
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return err
	}
	videoFile := "video.mp4"
	thumbFile := ""
	var dbSubs []db.Subtitle
	var dbCues []db.SubtitleCue

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		switch {
		case lower == "video.mp4" || lower == "video.mkv" || lower == "video.webm":
			videoFile = name
		case strings.HasPrefix(lower, "thumbnail."):
			thumbFile = name
		case strings.HasPrefix(lower, "subs.") && strings.HasSuffix(lower, ".vtt"):
			isAuto := strings.HasSuffix(lower, ".auto.vtt")
			trimmed := strings.TrimPrefix(lower, "subs.")
			trimmed = strings.TrimSuffix(trimmed, ".auto.vtt")
			trimmed = strings.TrimSuffix(trimmed, ".vtt")
			if trimmed == "" {
				continue
			}
			dbSubs = append(dbSubs, db.Subtitle{
				Lang:     trimmed,
				Label:    subtitle.LanguageLabel(trimmed, isAuto),
				IsAuto:   isAuto,
				Format:   "vtt",
				FilePath: name,
			})
			if cues, err := subtitle.ParseVTTFile(filepath.Join(absDir, name)); err == nil {
				for _, c := range cues {
					dbCues = append(dbCues, db.SubtitleCue{
						Lang:     trimmed,
						StartSec: c.StartSec,
						EndSec:   c.EndSec,
						Text:     c.Text,
					})
				}
			}
		}
	}

	// Load SHA256SUMS if present; otherwise generate them now.
	digests, err := integrity.ReadSums(absDir)
	if err != nil || len(digests) == 0 {
		digests, err = integrity.ComputeDir(absDir)
		if err != nil {
			return err
		}
		_ = integrity.WriteSums(absDir, digests)
	}
	verifyRes, overall := integrity.VerifyExpected(absDir, digests)
	var totalSize int64
	now := time.Now().UTC()
	checksums := make([]db.FileChecksum, 0, len(verifyRes))
	for _, r := range verifyRes {
		totalSize += r.SizeBytes
		checksums = append(checksums, db.FileChecksum{
			RelPath:    r.RelPath,
			SHA256:     r.ExpectedSHA256,
			SizeBytes:  r.SizeBytes,
			VerifiedAt: &now,
			Status:     r.Status,
		})
	}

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

	chapters := make([]db.Chapter, 0, len(meta.Chapters))
	for i, ch := range meta.Chapters {
		chapters = append(chapters, db.Chapter{
			Idx:      i,
			Title:    ch.Title,
			StartSec: ch.StartTime,
			EndSec:   ch.EndTime,
		})
	}

	_, err = m.store.UpsertVideo(ctx, db.UpsertVideoInput{
		Channel: &db.Channel{
			Source:    sourceName,
			ChannelID: channelID,
			Name:      uploader,
			URL:       channelURL,
		},
		Video: db.Video{
			Source:          sourceName,
			SourceID:        meta.ID,
			UploaderName:    uploader,
			Title:           meta.Title,
			Description:     meta.Description,
			UploadDate:      meta.UploadDate,
			DurationSec:     int(meta.Duration),
			Width:           meta.Width,
			Height:          meta.Height,
			VideoCodec:      meta.VCodec,
			AudioCodec:      meta.ACodec,
			FilesizeBytes:   totalSize,
			DirPath:         relSlash,
			VideoFile:       videoFile,
			ThumbnailFile:   thumbFile,
			InfoFile:        "info.json",
			OriginalURL:     meta.WebpageURL,
			Language:        meta.Language,
			IntegrityStatus: overall,
			LastVerifiedAt:  &now,
		},
		Chapters:  chapters,
		Subtitles: dbSubs,
		Cues:      dbCues,
		Checksums: checksums,
	})
	return err
}

// BuildRelativeDir constructs a clean, cross-platform, chronologically sorted archive path.
func BuildRelativeDir(sourceName, uploader, channelID, uploadDate, title, videoID string) string {
	if sourceName == "" {
		sourceName = "youtube"
	}
	year := "unknown"
	datePrefix := "00000000"
	if len(uploadDate) >= 8 {
		year = uploadDate[:4]
		datePrefix = uploadDate[:8]
	} else if len(uploadDate) >= 4 {
		year = uploadDate[:4]
		datePrefix = uploadDate
	}

	channelFolder := fmt.Sprintf("%s [%s]", SafeSlug(uploader, 48), SafeSlug(channelID, 32))
	videoFolder := fmt.Sprintf("%s_%s [%s]", datePrefix, SafeSlug(title, 64), SafeSlug(videoID, 32))
	return filepath.Join(sourceName, channelFolder, year, videoFolder)
}

var unsafePathRe = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)
var multiUnderscoreRe = regexp.MustCompile(`[\s_]+`)

// SafeSlug converts arbitrary titles/names into portable, readable directory names.
func SafeSlug(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	s = unsafePathRe.ReplaceAllString(s, "_")
	s = multiUnderscoreRe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "._- ")
	if s == "" {
		return "untitled"
	}
	runes := []rune(s)
	if maxRunes > 0 && len(runes) > maxRunes {
		s = strings.TrimRight(string(runes[:maxRunes]), "._- ")
	}
	return s
}

func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Fallback for cross-filesystem move: copy recursively then remove src.
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		sp := filepath.Join(src, e.Name())
		dp := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := moveDir(sp, dp); err != nil {
				return err
			}
			continue
		}
		if err := copyFile(sp, dp); err != nil {
			return err
		}
	}
	return os.RemoveAll(src)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func appendArchiveLog(path, sourceName, sourceID string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s %s\n", sourceName, sourceID)
	return err
}
