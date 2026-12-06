package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database connection and exposes typed archival queries.
type Store struct {
	db *sql.DB
}

// Open initializes (or opens) the SQLite database at path and applies the schema.
func Open(path string) (*Store, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	dsn := path
	if path != ":memory:" {
		dsn = path + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	} else {
		dsn = ":memory:?_pragma=foreign_keys(ON)"
	}

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite handles concurrent readers best with a single writer or bounded pool;
	// keeping MaxOpenConns=1 avoids SQLITE_BUSY write contention in embedded mode.
	sqlDB.SetMaxOpenConns(1)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	if _, err := sqlDB.Exec(schemaSQL); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}

	if err := runMigrations(sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	return &Store{db: sqlDB}, nil
}

func runMigrations(sqlDB *sql.DB) error {
	cols, err := tableColumns(sqlDB, "videos")
	if err != nil {
		return err
	}
	additions := []struct {
		col string
		ddl string
	}{
		{"watch_position_sec", "ALTER TABLE videos ADD COLUMN watch_position_sec REAL NOT NULL DEFAULT 0"},
		{"watched", "ALTER TABLE videos ADD COLUMN watched INTEGER NOT NULL DEFAULT 0"},
		{"last_watched_at", "ALTER TABLE videos ADD COLUMN last_watched_at DATETIME"},
	}
	for _, a := range additions {
		if !cols[a.col] {
			if _, err := sqlDB.Exec(a.ddl); err != nil {
				return fmt.Errorf("add column videos.%s: %w", a.col, err)
			}
		}
	}
	return nil
}

func tableColumns(sqlDB *sql.DB, table string) (map[string]bool, error) {
	rows, err := sqlDB.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Channel represents a video creator / channel.
type Channel struct {
	ID          int64  `json:"id"`
	Source      string `json:"source"`
	ChannelID   string `json:"channel_id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Description string `json:"description"`
	VideoCount  int    `json:"video_count,omitempty"`
}

// Video represents an archived video record.
type Video struct {
	ID              int64      `json:"id"`
	Source          string     `json:"source"`
	SourceID        string     `json:"source_id"`
	ChannelDBID     *int64     `json:"channel_db_id,omitempty"`
	UploaderName    string     `json:"uploader_name"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	UploadDate      string     `json:"upload_date"`
	DurationSec     int        `json:"duration_sec"`
	Width           int        `json:"width"`
	Height          int        `json:"height"`
	VideoCodec      string     `json:"video_codec"`
	AudioCodec      string     `json:"audio_codec"`
	FilesizeBytes   int64      `json:"filesize_bytes"`
	DirPath         string     `json:"dir_path"`
	VideoFile       string     `json:"video_file"`
	ThumbnailFile   string     `json:"thumbnail_file"`
	InfoFile        string     `json:"info_file"`
	OriginalURL     string     `json:"original_url"`
	Language        string     `json:"language"`
	ArchivedAt      time.Time  `json:"archived_at"`
	IntegrityStatus  string     `json:"integrity_status"`
	LastVerifiedAt   *time.Time `json:"last_verified_at,omitempty"`
	WatchPositionSec float64    `json:"watch_position_sec"`
	Watched          bool       `json:"watched"`
	LastWatchedAt    *time.Time `json:"last_watched_at,omitempty"`
	SubtitleLangs    []string   `json:"subtitle_langs,omitempty"`
}

// Chapter represents a timestamped chapter inside a video.
type Chapter struct {
	ID       int64   `json:"id"`
	VideoID  int64   `json:"video_id"`
	Idx      int     `json:"idx"`
	Title    string  `json:"title"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
}

// Subtitle represents an archived subtitle track file.
type Subtitle struct {
	ID       int64  `json:"id"`
	VideoID  int64  `json:"video_id"`
	Lang     string `json:"lang"`
	Label    string `json:"label"`
	IsAuto   bool   `json:"is_auto"`
	Format   string `json:"format"`
	FilePath string `json:"file_path"`
}

// SubtitleCue represents a single timestamped line from a subtitle track.
type SubtitleCue struct {
	ID       int64   `json:"id"`
	VideoID  int64   `json:"video_id"`
	Lang     string  `json:"lang"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	Text     string  `json:"text"`
}

// FileChecksum tracks SHA-256 integrity for a single archived file.
type FileChecksum struct {
	ID         int64      `json:"id"`
	VideoID    int64      `json:"video_id"`
	RelPath    string     `json:"rel_path"`
	SHA256     string     `json:"sha256"`
	SizeBytes  int64      `json:"size_bytes"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
	Status     string     `json:"status"`
}

// DownloadJob represents a queued, active, or finished download task.
type DownloadJob struct {
	ID             int64     `json:"id"`
	URL            string    `json:"url"`
	Source         string    `json:"source"`
	JobType        string    `json:"job_type"`
	Title          string    `json:"title"`
	Status         string    `json:"status"`
	ProgressPct    float64   `json:"progress_pct"`
	Speed          string    `json:"speed"`
	ETA            string    `json:"eta"`
	CurrentItem    string    `json:"current_item"`
	TotalItems     int       `json:"total_items"`
	CompletedItems int       `json:"completed_items"`
	OptionsJSON    string    `json:"options_json"`
	ErrorMsg       string    `json:"error_msg"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// SearchHit groups a matching video with any matching timestamped subtitle cues.
type SearchHit struct {
	Video       Video      `json:"video"`
	MetaSnippet string     `json:"meta_snippet,omitempty"`
	CueMatches  []CueMatch `json:"cue_matches,omitempty"`
}

// CueMatch is a single FTS5 subtitle match with its playback timestamp.
type CueMatch struct {
	Lang     string  `json:"lang"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	Snippet  string  `json:"snippet"`
}

// Stats summarizes archive size and health.
type Stats struct {
	TotalVideos      int   `json:"total_videos"`
	TotalChannels    int   `json:"total_channels"`
	TotalDurationSec int64 `json:"total_duration_sec"`
	TotalBytes       int64 `json:"total_bytes"`
	TotalSubtitles   int   `json:"total_subtitles"`
	TotalCues        int   `json:"total_cues"`
	CorruptedVideos  int   `json:"corrupted_videos"`
	MissingVideos    int   `json:"missing_videos"`
}

// VideoDetail bundles a video with its chapters, subtitles, and checksums.
type VideoDetail struct {
	Video     Video          `json:"video"`
	Chapters  []Chapter      `json:"chapters"`
	Subtitles []Subtitle     `json:"subtitles"`
	Checksums []FileChecksum `json:"checksums"`
}

// UpsertVideoInput bundles all metadata for inserting/updating an archived video atomically.
type UpsertVideoInput struct {
	Channel   *Channel
	Video     Video
	Chapters  []Chapter
	Subtitles []Subtitle
	Cues      []SubtitleCue
	Checksums []FileChecksum
}

// BuildFTSQuery converts raw user search text into a safe FTS5 MATCH expression.
// Each whitespace-separated term is quoted and matched as a prefix ("term"*).
func BuildFTSQuery(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		cleaned := strings.ReplaceAll(f, `"`, ``)
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == "" {
			continue
		}
		parts = append(parts, `"`+cleaned+`"*`)
	}
	return strings.Join(parts, " ")
}

// ResetArchiveTables clears archive metadata tables while preserving download_jobs (used by reindex).
func (s *Store) ResetArchiveTables(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmts := []string{
		`DELETE FROM file_checksums`,
		`DELETE FROM subtitle_cues`,
		`DELETE FROM subtitles`,
		`DELETE FROM chapters`,
		`DELETE FROM videos`,
		`DELETE FROM channels`,
		`INSERT INTO videos_fts(videos_fts) VALUES('rebuild')`,
		`INSERT INTO cues_fts(cues_fts) VALUES('rebuild')`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("reset archive (%s): %w", stmt, err)
		}
	}
	return tx.Commit()
}
