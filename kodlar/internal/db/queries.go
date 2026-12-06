package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("not found")

// UpsertVideo inserts or replaces a video and all its associated records atomically.
func (s *Store) UpsertVideo(ctx context.Context, in UpsertVideoInput) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var channelDBID sql.NullInt64
	if in.Channel != nil && in.Channel.ChannelID != "" {
		cid, err := upsertChannelTx(ctx, tx, in.Channel)
		if err != nil {
			return 0, fmt.Errorf("upsert channel: %w", err)
		}
		channelDBID = sql.NullInt64{Int64: cid, Valid: true}
	}

	var existingID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM videos WHERE source = ? AND source_id = ?`,
		in.Video.Source, in.Video.SourceID,
	).Scan(&existingID)

	integrityStatus := in.Video.IntegrityStatus
	if integrityStatus == "" {
		integrityStatus = "ok"
	}
	videoFile := in.Video.VideoFile
	if videoFile == "" {
		videoFile = "video.mp4"
	}
	infoFile := in.Video.InfoFile
	if infoFile == "" {
		infoFile = "info.json"
	}
	archivedAt := in.Video.ArchivedAt
	if archivedAt.IsZero() {
		archivedAt = time.Now().UTC()
	}

	var videoID int64
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx, `
			INSERT INTO videos (
				source, source_id, channel_db_id, uploader_name, title, description,
				upload_date, duration_sec, width, height, video_codec, audio_codec,
				filesize_bytes, dir_path, video_file, thumbnail_file, info_file,
				original_url, language, archived_at, integrity_status, last_verified_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.Video.Source, in.Video.SourceID, channelDBID, in.Video.UploaderName,
			in.Video.Title, in.Video.Description, in.Video.UploadDate, in.Video.DurationSec,
			in.Video.Width, in.Video.Height, in.Video.VideoCodec, in.Video.AudioCodec,
			in.Video.FilesizeBytes, in.Video.DirPath, videoFile, in.Video.ThumbnailFile,
			infoFile, in.Video.OriginalURL, in.Video.Language, archivedAt.UTC(),
			integrityStatus, in.Video.LastVerifiedAt,
		)
		if err != nil {
			return 0, fmt.Errorf("insert video: %w", err)
		}
		videoID, err = res.LastInsertId()
		if err != nil {
			return 0, err
		}
	case err != nil:
		return 0, err
	default:
		videoID = existingID
		_, err = tx.ExecContext(ctx, `
			UPDATE videos SET
				channel_db_id = ?, uploader_name = ?, title = ?, description = ?,
				upload_date = ?, duration_sec = ?, width = ?, height = ?,
				video_codec = ?, audio_codec = ?, filesize_bytes = ?, dir_path = ?,
				video_file = ?, thumbnail_file = ?, info_file = ?, original_url = ?,
				language = ?, integrity_status = ?, last_verified_at = ?
			WHERE id = ?`,
			channelDBID, in.Video.UploaderName, in.Video.Title, in.Video.Description,
			in.Video.UploadDate, in.Video.DurationSec, in.Video.Width, in.Video.Height,
			in.Video.VideoCodec, in.Video.AudioCodec, in.Video.FilesizeBytes, in.Video.DirPath,
			videoFile, in.Video.ThumbnailFile, infoFile, in.Video.OriginalURL,
			in.Video.Language, integrityStatus, in.Video.LastVerifiedAt, videoID,
		)
		if err != nil {
			return 0, fmt.Errorf("update video: %w", err)
		}
		for _, tbl := range []string{"chapters", "subtitles", "subtitle_cues", "file_checksums"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl+` WHERE video_id = ?`, videoID); err != nil {
				return 0, fmt.Errorf("clear %s: %w", tbl, err)
			}
		}
	}

	if len(in.Chapters) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO chapters (video_id, idx, title, start_sec, end_sec)
			VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return 0, err
		}
		for i, ch := range in.Chapters {
			idx := ch.Idx
			if idx == 0 {
				idx = i
			}
			if _, err := stmt.ExecContext(ctx, videoID, idx, ch.Title, ch.StartSec, ch.EndSec); err != nil {
				_ = stmt.Close()
				return 0, fmt.Errorf("insert chapter: %w", err)
			}
		}
		_ = stmt.Close()
	}

	if len(in.Subtitles) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO subtitles (video_id, lang, label, is_auto, format, file_path)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(video_id, lang) DO UPDATE SET
				label = excluded.label, is_auto = excluded.is_auto,
				format = excluded.format, file_path = excluded.file_path`)
		if err != nil {
			return 0, err
		}
		for _, sub := range in.Subtitles {
			autoInt := 0
			if sub.IsAuto {
				autoInt = 1
			}
			format := sub.Format
			if format == "" {
				format = "vtt"
			}
			if _, err := stmt.ExecContext(ctx, videoID, sub.Lang, sub.Label, autoInt, format, sub.FilePath); err != nil {
				_ = stmt.Close()
				return 0, fmt.Errorf("insert subtitle: %w", err)
			}
		}
		_ = stmt.Close()
	}

	if len(in.Cues) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO subtitle_cues (video_id, lang, start_sec, end_sec, text)
			VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return 0, err
		}
		for _, cue := range in.Cues {
			if _, err := stmt.ExecContext(ctx, videoID, cue.Lang, cue.StartSec, cue.EndSec, cue.Text); err != nil {
				_ = stmt.Close()
				return 0, fmt.Errorf("insert cue: %w", err)
			}
		}
		_ = stmt.Close()
	}

	if len(in.Checksums) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO file_checksums (video_id, rel_path, sha256, size_bytes, verified_at, status)
			VALUES (?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return 0, err
		}
		now := time.Now().UTC()
		for _, cs := range in.Checksums {
			st := cs.Status
			if st == "" {
				st = "ok"
			}
			vt := cs.VerifiedAt
			if vt == nil {
				vt = &now
			}
			if _, err := stmt.ExecContext(ctx, videoID, cs.RelPath, cs.SHA256, cs.SizeBytes, vt, st); err != nil {
				_ = stmt.Close()
				return 0, fmt.Errorf("insert checksum: %w", err)
			}
		}
		_ = stmt.Close()
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return videoID, nil
}

func upsertChannelTx(ctx context.Context, tx *sql.Tx, ch *Channel) (int64, error) {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO channels (source, channel_id, name, url, description)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(source, channel_id) DO UPDATE SET
			name = excluded.name,
			url = CASE WHEN excluded.url != '' THEN excluded.url ELSE channels.url END,
			description = CASE WHEN excluded.description != '' THEN excluded.description ELSE channels.description END,
			updated_at = CURRENT_TIMESTAMP`,
		ch.Source, ch.ChannelID, ch.Name, ch.URL, ch.Description,
	)
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM channels WHERE source = ? AND channel_id = ?`,
		ch.Source, ch.ChannelID,
	).Scan(&id)
	return id, err
}

// HasVideo checks whether a video from a given source is already archived.
func (s *Store) HasVideo(ctx context.Context, source, sourceID string) (bool, error) {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM videos WHERE source = ? AND source_id = ?`,
		source, sourceID,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ListChannels returns all channels with archived video counts.
func (s *Store) ListChannels(ctx context.Context) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.source, c.channel_id, c.name, c.url, c.description, COUNT(v.id) as video_count
		FROM channels c
		LEFT JOIN videos v ON v.channel_db_id = c.id
		GROUP BY c.id
		ORDER BY video_count DESC, c.name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []Channel
	for rows.Next() {
		var c Channel
		if err := rows.Scan(&c.ID, &c.Source, &c.ChannelID, &c.Name, &c.URL, &c.Description, &c.VideoCount); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// ListVideosFilter configures video listing pagination and filters.
type ListVideosFilter struct {
	ChannelID int64
	Source    string
	Limit     int
	Offset    int
	SortBy    string // "archived", "upload_date", "title", "duration"
}

// ListVideos returns archived videos matching filter.
func (s *Store) ListVideos(ctx context.Context, f ListVideosFilter) ([]Video, error) {
	if f.Limit <= 0 {
		f.Limit = 60
	}
	var where []string
	var args []any
	if f.ChannelID > 0 {
		where = append(where, "channel_db_id = ?")
		args = append(args, f.ChannelID)
	}
	if f.Source != "" {
		where = append(where, "source = ?")
		args = append(args, f.Source)
	}

	orderBy := "archived_at DESC, id DESC"
	switch f.SortBy {
	case "upload_date":
		orderBy = "upload_date DESC, id DESC"
	case "title":
		orderBy = "title COLLATE NOCASE ASC"
	case "duration":
		orderBy = "duration_sec DESC"
	case "last_watched":
		orderBy = "CASE WHEN last_watched_at IS NULL THEN 1 ELSE 0 END ASC, last_watched_at DESC, archived_at DESC"
	}

	q := `SELECT ` + videoSelectCols + ` FROM videos`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY ` + orderBy + ` LIMIT ? OFFSET ?`
	args = append(args, f.Limit, f.Offset)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	videos, err := scanVideos(rows)
	if err != nil {
		return nil, err
	}
	if err := s.attachSubtitleLangs(ctx, videos); err != nil {
		return nil, err
	}
	return videos, nil
}

// GetVideoByID fetches full video details including chapters, subtitles, and checksums.
func (s *Store) GetVideoByID(ctx context.Context, id int64) (*VideoDetail, error) {
	v, err := s.getVideoRow(ctx, `WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	return s.hydrateVideoDetail(ctx, v)
}

// GetVideoBySourceID fetches full video details by (source, source_id).
func (s *Store) GetVideoBySourceID(ctx context.Context, source, sourceID string) (*VideoDetail, error) {
	v, err := s.getVideoRow(ctx, `WHERE source = ? AND source_id = ?`, source, sourceID)
	if err != nil {
		return nil, err
	}
	return s.hydrateVideoDetail(ctx, v)
}

func (s *Store) getVideoRow(ctx context.Context, where string, args ...any) (Video, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+videoSelectCols+` FROM videos `+where, args...)
	var v Video
	var chID sql.NullInt64
	var lastVer sql.NullTime
	var watchedInt int
	var lastWatched sql.NullTime
	err := row.Scan(
		&v.ID, &v.Source, &v.SourceID, &chID, &v.UploaderName,
		&v.Title, &v.Description, &v.UploadDate, &v.DurationSec,
		&v.Width, &v.Height, &v.VideoCodec, &v.AudioCodec, &v.FilesizeBytes,
		&v.DirPath, &v.VideoFile, &v.ThumbnailFile, &v.InfoFile,
		&v.OriginalURL, &v.Language, &v.ArchivedAt, &v.IntegrityStatus, &lastVer,
		&v.WatchPositionSec, &watchedInt, &lastWatched,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	if chID.Valid {
		val := chID.Int64
		v.ChannelDBID = &val
	}
	if lastVer.Valid {
		t := lastVer.Time
		v.LastVerifiedAt = &t
	}
	v.Watched = watchedInt != 0
	if lastWatched.Valid {
		t := lastWatched.Time
		v.LastWatchedAt = &t
	}
	return v, nil
}

func (s *Store) hydrateVideoDetail(ctx context.Context, v Video) (*VideoDetail, error) {
	chapters, err := s.ListChapters(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	subs, err := s.ListSubtitles(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	for _, sub := range subs {
		v.SubtitleLangs = append(v.SubtitleLangs, sub.Lang)
	}
	checksums, err := s.ListChecksums(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	return &VideoDetail{
		Video:     v,
		Chapters:  chapters,
		Subtitles: subs,
		Checksums: checksums,
	}, nil
}

// ListChapters returns chapters ordered by start time.
func (s *Store) ListChapters(ctx context.Context, videoID int64) ([]Chapter, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, video_id, idx, title, start_sec, end_sec FROM chapters WHERE video_id = ? ORDER BY idx ASC`,
		videoID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []Chapter
	for rows.Next() {
		var c Chapter
		if err := rows.Scan(&c.ID, &c.VideoID, &c.Idx, &c.Title, &c.StartSec, &c.EndSec); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// ListSubtitles returns archived subtitle tracks for a video.
func (s *Store) ListSubtitles(ctx context.Context, videoID int64) ([]Subtitle, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, video_id, lang, label, is_auto, format, file_path FROM subtitles WHERE video_id = ? ORDER BY is_auto ASC, lang ASC`,
		videoID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []Subtitle
	for rows.Next() {
		var sub Subtitle
		var autoInt int
		if err := rows.Scan(&sub.ID, &sub.VideoID, &sub.Lang, &sub.Label, &autoInt, &sub.Format, &sub.FilePath); err != nil {
			return nil, err
		}
		sub.IsAuto = autoInt != 0
		list = append(list, sub)
	}
	return list, rows.Err()
}

// ListSubtitleCues returns all cues for a video (optionally filtered by language).
func (s *Store) ListSubtitleCues(ctx context.Context, videoID int64, lang string) ([]SubtitleCue, error) {
	var rows *sql.Rows
	var err error
	if lang != "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, video_id, lang, start_sec, end_sec, text FROM subtitle_cues WHERE video_id = ? AND lang = ? ORDER BY start_sec ASC`,
			videoID, lang,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, video_id, lang, start_sec, end_sec, text FROM subtitle_cues WHERE video_id = ? ORDER BY lang ASC, start_sec ASC`,
			videoID,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []SubtitleCue
	for rows.Next() {
		var c SubtitleCue
		if err := rows.Scan(&c.ID, &c.VideoID, &c.Lang, &c.StartSec, &c.EndSec, &c.Text); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// ListChecksums returns checksum rows for a video.
func (s *Store) ListChecksums(ctx context.Context, videoID int64) ([]FileChecksum, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, video_id, rel_path, sha256, size_bytes, verified_at, status FROM file_checksums WHERE video_id = ? ORDER BY rel_path ASC`,
		videoID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []FileChecksum
	for rows.Next() {
		var cs FileChecksum
		var vt sql.NullTime
		if err := rows.Scan(&cs.ID, &cs.VideoID, &cs.RelPath, &cs.SHA256, &cs.SizeBytes, &vt, &cs.Status); err != nil {
			return nil, err
		}
		if vt.Valid {
			t := vt.Time
			cs.VerifiedAt = &t
		}
		list = append(list, cs)
	}
	return list, rows.Err()
}

// UpdateIntegrityResult persists per-file and video-level integrity verification statuses.
func (s *Store) UpdateIntegrityResult(ctx context.Context, videoID int64, videoStatus string, files []FileChecksum) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx,
		`UPDATE videos SET integrity_status = ?, last_verified_at = ? WHERE id = ?`,
		videoStatus, now, videoID,
	); err != nil {
		return err
	}
	for _, f := range files {
		if _, err := tx.ExecContext(ctx,
			`UPDATE file_checksums SET status = ?, verified_at = ? WHERE video_id = ? AND rel_path = ?`,
			f.Status, now, videoID, f.RelPath,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Search performs FTS5 full-text search across both video metadata and timestamped subtitle cues.
func (s *Store) Search(ctx context.Context, query string, lang string, limit int) ([]SearchHit, error) {
	fts := BuildFTSQuery(query)
	if fts == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 30
	}

	type hitAccum struct {
		videoID     int64
		rank        float64
		metaSnippet string
		cues        []CueMatch
	}
	byVideo := map[int64]*hitAccum{}

	// 1. Metadata search (title, description, uploader)
	metaRows, err := s.db.QueryContext(ctx, `
		SELECT rowid, bm25(videos_fts, 10.0, 2.0, 4.0) AS score,
		       snippet(videos_fts, 1, '<mark>', '</mark>', '…', 20)
		FROM videos_fts
		WHERE videos_fts MATCH ?
		ORDER BY score ASC
		LIMIT ?`, fts, limit*2)
	if err != nil {
		return nil, fmt.Errorf("search metadata: %w", err)
	}
	for metaRows.Next() {
		var vid int64
		var score float64
		var snip string
		if err := metaRows.Scan(&vid, &score, &snip); err != nil {
			_ = metaRows.Close()
			return nil, err
		}
		byVideo[vid] = &hitAccum{
			videoID:     vid,
			rank:        score - 5.0, // boost metadata matches slightly
			metaSnippet: snip,
		}
	}
	_ = metaRows.Close()

	// 2. Subtitle cue search (timestamped transcript matches)
	cueSQL := `
		SELECT sc.video_id, sc.lang, sc.start_sec, sc.end_sec,
		       snippet(cues_fts, 0, '<mark>', '</mark>', '…', 18),
		       bm25(cues_fts) AS score
		FROM cues_fts
		JOIN subtitle_cues sc ON sc.id = cues_fts.rowid
		WHERE cues_fts MATCH ?`
	args := []any{fts}
	if lang != "" {
		cueSQL += ` AND sc.lang = ?`
		args = append(args, lang)
	}
	cueSQL += ` ORDER BY score ASC LIMIT ?`
	args = append(args, limit*8)

	cueRows, err := s.db.QueryContext(ctx, cueSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("search subtitles: %w", err)
	}
	for cueRows.Next() {
		var vid int64
		var cm CueMatch
		var score float64
		if err := cueRows.Scan(&vid, &cm.Lang, &cm.StartSec, &cm.EndSec, &cm.Snippet, &score); err != nil {
			_ = cueRows.Close()
			return nil, err
		}
		acc, ok := byVideo[vid]
		if !ok {
			acc = &hitAccum{videoID: vid, rank: score}
			byVideo[vid] = acc
		}
		if len(acc.cues) < 5 {
			acc.cues = append(acc.cues, cm)
		}
	}
	_ = cueRows.Close()

	if len(byVideo) == 0 {
		return nil, nil
	}

	ordered := make([]*hitAccum, 0, len(byVideo))
	for _, acc := range byVideo {
		sort.Slice(acc.cues, func(i, j int) bool {
			return acc.cues[i].StartSec < acc.cues[j].StartSec
		})
		ordered = append(ordered, acc)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].rank == ordered[j].rank {
			return ordered[i].videoID > ordered[j].videoID
		}
		return ordered[i].rank < ordered[j].rank
	})
	if len(ordered) > limit {
		ordered = ordered[:limit]
	}

	hits := make([]SearchHit, 0, len(ordered))
	for _, acc := range ordered {
		v, err := s.getVideoRow(ctx, `WHERE id = ?`, acc.videoID)
		if err != nil {
			continue
		}
		subs, _ := s.ListSubtitles(ctx, v.ID)
		for _, sub := range subs {
			v.SubtitleLangs = append(v.SubtitleLangs, sub.Lang)
		}
		hits = append(hits, SearchHit{
			Video:       v,
			MetaSnippet: acc.metaSnippet,
			CueMatches:  acc.cues,
		})
	}
	return hits, nil
}

// GetStats returns aggregate archive metrics.
func (s *Store) GetStats(ctx context.Context) (Stats, error) {
	var st Stats
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(duration_sec), 0),
			COALESCE(SUM(filesize_bytes), 0),
			COALESCE(SUM(CASE WHEN integrity_status = 'corrupted' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN integrity_status = 'missing' THEN 1 ELSE 0 END), 0)
		FROM videos`).Scan(
		&st.TotalVideos, &st.TotalDurationSec, &st.TotalBytes, &st.CorruptedVideos, &st.MissingVideos,
	)
	if err != nil {
		return st, err
	}
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channels`).Scan(&st.TotalChannels)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM subtitles`).Scan(&st.TotalSubtitles)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM subtitle_cues`).Scan(&st.TotalCues)
	return st, nil
}

// --- Download Job Queue Persistence ---

// CreateJob inserts a new queued download job.
func (s *Store) CreateJob(ctx context.Context, job DownloadJob) (DownloadJob, error) {
	if job.Source == "" {
		job.Source = "youtube"
	}
	if job.JobType == "" {
		job.JobType = "auto"
	}
	if job.Status == "" {
		job.Status = "queued"
	}
	if job.OptionsJSON == "" {
		job.OptionsJSON = "{}"
	}
	if job.TotalItems <= 0 {
		job.TotalItems = 1
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO download_jobs (
			url, source, job_type, title, status, progress_pct, speed, eta,
			current_item, total_items, completed_items, options_json, error_msg, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		job.URL, job.Source, job.JobType, job.Title, job.Status, job.ProgressPct,
		job.Speed, job.ETA, job.CurrentItem, job.TotalItems, job.CompletedItems,
		job.OptionsJSON, job.ErrorMsg, now, now,
	)
	if err != nil {
		return job, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return job, err
	}
	return s.GetJob(ctx, id)
}

// GetJob returns a single download job by ID.
func (s *Store) GetJob(ctx context.Context, id int64) (DownloadJob, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+jobSelectCols+` FROM download_jobs WHERE id = ?`, id)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return j, ErrNotFound
	}
	return j, err
}

// UpdateJob persists state changes for a download job.
func (s *Store) UpdateJob(ctx context.Context, job DownloadJob) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE download_jobs SET
			job_type = ?, title = ?, status = ?, progress_pct = ?, speed = ?, eta = ?,
			current_item = ?, total_items = ?, completed_items = ?, error_msg = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`,
		job.JobType, job.Title, job.Status, job.ProgressPct, job.Speed, job.ETA,
		job.CurrentItem, job.TotalItems, job.CompletedItems, job.ErrorMsg, job.ID,
	)
	return err
}

// ListJobs returns recent download jobs (newest first).
func (s *Store) ListJobs(ctx context.Context, limit int) ([]DownloadJob, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobSelectCols+` FROM download_jobs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []DownloadJob
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// RequeueInterruptedJobs resets in-progress jobs back to queued on startup after an unclean shutdown.
func (s *Store) RequeueInterruptedJobs(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE download_jobs
		SET status = 'queued', speed = '', eta = '', updated_at = CURRENT_TIMESTAMP
		WHERE status IN ('probing', 'downloading', 'postprocessing')`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// NextQueuedJob fetches the oldest queued job.
func (s *Store) NextQueuedJob(ctx context.Context) (*DownloadJob, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+jobSelectCols+` FROM download_jobs WHERE status = 'queued' ORDER BY id ASC LIMIT 1`,
	)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// DeleteJob removes a job record.
func (s *Store) DeleteJob(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM download_jobs WHERE id = ?`, id)
	return err
}

// UpdateWatchProgress stores the playback position (seconds) and watched status for a video.
func (s *Store) UpdateWatchProgress(ctx context.Context, videoID int64, positionSec float64, watched bool) error {
	if positionSec < 0 {
		positionSec = 0
	}
	watchedInt := 0
	if watched {
		watchedInt = 1
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE videos
		SET watch_position_sec = ?, watched = ?, last_watched_at = ?
		WHERE id = ?`,
		positionSec, watchedInt, time.Now().UTC(), videoID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateWatchProgressBySource restores watch progress by (source, source_id), e.g. after a reindex.
func (s *Store) UpdateWatchProgressBySource(ctx context.Context, source, sourceID string, positionSec float64, watched bool, lastWatched *time.Time) error {
	watchedInt := 0
	if watched {
		watchedInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE videos
		SET watch_position_sec = ?, watched = ?, last_watched_at = ?
		WHERE source = ? AND source_id = ?`,
		positionSec, watchedInt, lastWatched, source, sourceID,
	)
	return err
}

// DeleteVideo removes a video record (cascading chapters, subtitles, cues, checksums, and FTS5 triggers)
// and prunes its channel record if no videos remain for that channel.
func (s *Store) DeleteVideo(ctx context.Context, videoID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var chID sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT channel_db_id FROM videos WHERE id = ?`, videoID).Scan(&chID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM videos WHERE id = ?`, videoID); err != nil {
		return err
	}

	if chID.Valid {
		_, _ = tx.ExecContext(ctx, `
			DELETE FROM channels
			WHERE id = ? AND NOT EXISTS (SELECT 1 FROM videos WHERE channel_db_id = ?)`,
			chID.Int64, chID.Int64,
		)
	}
	return tx.Commit()
}

// UpdateVideoMetadata updates user-editable metadata fields on a video (FTS5 updates via trigger).
func (s *Store) UpdateVideoMetadata(ctx context.Context, videoID int64, title, uploaderName, description, uploadDate, language string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE videos
		SET title = ?, uploader_name = ?, description = ?, upload_date = ?, language = ?
		WHERE id = ?`,
		title, uploaderName, description, uploadDate, language, videoID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpsertFileChecksum updates or inserts a single file's SHA-256 checksum without touching other files.
func (s *Store) UpsertFileChecksum(ctx context.Context, videoID int64, cs FileChecksum) error {
	now := time.Now().UTC()
	st := cs.Status
	if st == "" {
		st = "ok"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO file_checksums (video_id, rel_path, sha256, size_bytes, verified_at, status)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(video_id, rel_path) DO UPDATE SET
			sha256 = excluded.sha256,
			size_bytes = excluded.size_bytes,
			verified_at = excluded.verified_at,
			status = excluded.status`,
		videoID, cs.RelPath, cs.SHA256, cs.SizeBytes, now, st,
	)
	return err
}

// UpsertVideoSubtitle adds or replaces a subtitle track and its indexed FTS5 cues for a video.
func (s *Store) UpsertVideoSubtitle(ctx context.Context, videoID int64, sub Subtitle, cues []SubtitleCue) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	autoInt := 0
	if sub.IsAuto {
		autoInt = 1
	}
	format := sub.Format
	if format == "" {
		format = "vtt"
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO subtitles (video_id, lang, label, is_auto, format, file_path)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(video_id, lang) DO UPDATE SET
			label = excluded.label,
			is_auto = excluded.is_auto,
			format = excluded.format,
			file_path = excluded.file_path`,
		videoID, sub.Lang, sub.Label, autoInt, format, sub.FilePath,
	); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM subtitle_cues WHERE video_id = ? AND lang = ?`, videoID, sub.Lang); err != nil {
		return err
	}

	if len(cues) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO subtitle_cues (video_id, lang, start_sec, end_sec, text)
			VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		for _, c := range cues {
			if _, err := stmt.ExecContext(ctx, videoID, sub.Lang, c.StartSec, c.EndSec, c.Text); err != nil {
				_ = stmt.Close()
				return err
			}
		}
		_ = stmt.Close()
	}

	return tx.Commit()
}

// --- helpers ---

const videoSelectCols = `
	id, source, source_id, channel_db_id, uploader_name,
	title, description, upload_date, duration_sec,
	width, height, video_codec, audio_codec, filesize_bytes,
	dir_path, video_file, thumbnail_file, info_file,
	original_url, language, archived_at, integrity_status, last_verified_at,
	watch_position_sec, watched, last_watched_at
`

const jobSelectCols = `
	id, url, source, job_type, title, status, progress_pct, speed, eta,
	current_item, total_items, completed_items, options_json, error_msg, created_at, updated_at
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(r rowScanner) (DownloadJob, error) {
	var j DownloadJob
	err := r.Scan(
		&j.ID, &j.URL, &j.Source, &j.JobType, &j.Title, &j.Status,
		&j.ProgressPct, &j.Speed, &j.ETA, &j.CurrentItem, &j.TotalItems,
		&j.CompletedItems, &j.OptionsJSON, &j.ErrorMsg, &j.CreatedAt, &j.UpdatedAt,
	)
	return j, err
}

func scanVideos(rows *sql.Rows) ([]Video, error) {
	var list []Video
	for rows.Next() {
		var v Video
		var chID sql.NullInt64
		var lastVer sql.NullTime
		var watchedInt int
		var lastWatched sql.NullTime
		err := rows.Scan(
			&v.ID, &v.Source, &v.SourceID, &chID, &v.UploaderName,
			&v.Title, &v.Description, &v.UploadDate, &v.DurationSec,
			&v.Width, &v.Height, &v.VideoCodec, &v.AudioCodec, &v.FilesizeBytes,
			&v.DirPath, &v.VideoFile, &v.ThumbnailFile, &v.InfoFile,
			&v.OriginalURL, &v.Language, &v.ArchivedAt, &v.IntegrityStatus, &lastVer,
			&v.WatchPositionSec, &watchedInt, &lastWatched,
		)
		if err != nil {
			return nil, err
		}
		if chID.Valid {
			val := chID.Int64
			v.ChannelDBID = &val
		}
		if lastVer.Valid {
			t := lastVer.Time
			v.LastVerifiedAt = &t
		}
		v.Watched = watchedInt != 0
		if lastWatched.Valid {
			t := lastWatched.Time
			v.LastWatchedAt = &t
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

func (s *Store) attachSubtitleLangs(ctx context.Context, videos []Video) error {
	if len(videos) == 0 {
		return nil
	}
	idxByID := make(map[int64]int, len(videos))
	placeholders := make([]string, len(videos))
	args := make([]any, len(videos))
	for i, v := range videos {
		idxByID[v.ID] = i
		placeholders[i] = "?"
		args[i] = v.ID
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT video_id, lang FROM subtitles WHERE video_id IN (`+strings.Join(placeholders, ",")+`) ORDER BY is_auto ASC, lang ASC`,
		args...,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var vid int64
		var lang string
		if err := rows.Scan(&vid, &lang); err != nil {
			return err
		}
		if idx, ok := idxByID[vid]; ok {
			videos[idx].SubtitleLangs = append(videos[idx].SubtitleLangs, lang)
		}
	}
	return rows.Err()
}
