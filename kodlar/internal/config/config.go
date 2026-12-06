package config

import (
	"os"
	"path/filepath"
)

// Version is the application version displayed in CLI and Web UI footer.
// Overridden automatically by GitHub Actions release builds via -ldflags.
var Version = "0.3.0"

// DefaultGitHubRepo is the upstream repository used for self-updates.
var DefaultGitHubRepo = "sergenaras/arkvid"

// Config holds runtime configuration for arkvid.
type Config struct {
	ArchiveDir         string
	ModelsDir          string
	ListenAddr         string
	MaxHeight          int
	CookiesFromBrowser string
	CookiesFile        string
	SleepSeconds       int
	JSRuntime          string // "auto", "deno", "node", or ""
	TranscodeFallback  bool   // Transcode non-H.264 streams to H.264+AAC MP4 when YouTube omits H.264
	YTDLPPath          string
	FFmpegPath         string
	FFprobePath        string
	WhisperPath        string
	Concurrency        int
}

// Default returns sensible defaults tailored for offline durability and universal playback.
func Default() Config {
	archiveDir := os.Getenv("ARKVID_DIR")
	if archiveDir == "" {
		archiveDir = "./archive"
	}
	modelsDir := os.Getenv("ARKVID_MODELS_DIR")
	if modelsDir == "" {
		modelsDir = filepath.Join(archiveDir, "_models")
	}
	addr := os.Getenv("ARKVID_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	cookiesFile := os.Getenv("ARKVID_COOKIES_FILE")
	whisperBin := os.Getenv("ARKVID_WHISPER_BIN")
	if whisperBin == "" {
		whisperBin = "whisper-cli"
	}
	return Config{
		ArchiveDir:        archiveDir,
		ModelsDir:         modelsDir,
		ListenAddr:        addr,
		MaxHeight:         1080,
		CookiesFile:       cookiesFile,
		SleepSeconds:      2,
		JSRuntime:         "auto",
		TranscodeFallback: true,
		YTDLPPath:         "yt-dlp",
		FFmpegPath:        "ffmpeg",
		FFprobePath:       "ffprobe",
		WhisperPath:       whisperBin,
		Concurrency:       1,
	}
}

// EnsureDirs creates the archive root, staging, and models directories if they do not exist.
func (c Config) EnsureDirs() error {
	for _, dir := range []string{c.ArchiveDir, c.StagingDir(), c.ModelsDir} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// AbsArchiveDir returns the absolute path of the archive directory.
func (c Config) AbsArchiveDir() (string, error) {
	return filepath.Abs(c.ArchiveDir)
}

// DBPath returns the SQLite database file path inside the archive root.
func (c Config) DBPath() string {
	return filepath.Join(c.ArchiveDir, "archive.db")
}

// StagingDir returns the temporary download staging directory.
func (c Config) StagingDir() string {
	return filepath.Join(c.ArchiveDir, "_staging")
}

// YTDLPArchivePath returns the yt-dlp download archive text file path.
func (c Config) YTDLPArchivePath() string {
	return filepath.Join(c.ArchiveDir, "yt-dlp-archive.txt")
}
