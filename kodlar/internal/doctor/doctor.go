package doctor

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"arkvid/internal/procutil"
)

// Status represents the health of an external dependency.
type Status string

const (
	StatusOK      Status = "ok"
	StatusWarn    Status = "warn"
	StatusMissing Status = "missing"
)

// CheckResult describes a single dependency check.
type CheckResult struct {
	Name       string `json:"name"`
	Required   bool   `json:"required"`
	Status     Status `json:"status"`
	Path       string `json:"path,omitempty"`
	Version    string `json:"version,omitempty"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// Report aggregates all environment checks.
type Report struct {
	Ready      bool          `json:"ready"`
	JSRuntime  string        `json:"js_runtime"`
	Checks     []CheckResult `json:"checks"`
	CheckedAt  time.Time     `json:"checked_at"`
}

// Run inspects yt-dlp, ffmpeg, ffprobe, and JS runtimes (deno / node).
func Run(ctx context.Context, ytdlpBin, ffmpegBin, ffprobeBin string) Report {
	if ytdlpBin == "" {
		ytdlpBin = "yt-dlp"
	}
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	if ffprobeBin == "" {
		ffprobeBin = "ffprobe"
	}

	checks := []CheckResult{
		checkYTDLP(ctx, ytdlpBin),
		checkFFmpeg(ctx, ffmpegBin),
		checkFFprobe(ctx, ffprobeBin),
	}

	denoCheck := checkSimple(ctx, "deno", false, "--version", "YouTube JS challenge çözücü (yt-dlp tarafından önerilen)", "brew install deno")
	nodeCheck := checkSimple(ctx, "node", false, "--version", "Alternatif YouTube JS çalışma zamanı", "brew install node")

	jsRuntime := ""
	switch {
	case denoCheck.Status == StatusOK:
		jsRuntime = "deno"
		checks = append(checks, denoCheck)
	case nodeCheck.Status == StatusOK:
		jsRuntime = "node"
		checks = append(checks, nodeCheck)
	default:
		denoCheck.Status = StatusWarn
		denoCheck.Message = "Deno veya Node.js bulunamadı. Güncel YouTube videoları JS çalışma zamanı olmadan eksik format dönebilir."
		checks = append(checks, denoCheck)
	}

	whisperCheck := checkSimple(ctx, "whisper-cli", false, "--help", "Çevrimdışı yapay zeka transkripsiyon motoru (whisper.cpp) hazır.", "devops/build-native-mac.sh ile derlenir")
	if whisperCheck.Status == StatusOK {
		if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
			whisperCheck.Version = "whisper.cpp (Apple Metal GPU)"
		} else {
			whisperCheck.Version = "whisper.cpp (CPU)"
		}
	}
	checks = append(checks, whisperCheck)

	ready := true
	for _, c := range checks {
		if c.Required && c.Status == StatusMissing {
			ready = false
		}
	}

	return Report{
		Ready:     ready,
		JSRuntime: jsRuntime,
		Checks:    checks,
		CheckedAt: time.Now().UTC(),
	}
}

func checkYTDLP(ctx context.Context, bin string) CheckResult {
	path, err := exec.LookPath(bin)
	if err != nil {
		return CheckResult{
			Name:       "yt-dlp",
			Required:   true,
			Status:     StatusMissing,
			Message:    "yt-dlp bulunamadı.",
			Suggestion: "brew install yt-dlp",
		}
	}
	ver, err := runVersion(ctx, path, "--version")
	if err != nil {
		return CheckResult{
			Name:       "yt-dlp",
			Required:   true,
			Status:     StatusWarn,
			Path:       path,
			Message:    fmt.Sprintf("yt-dlp sürümü okunamadı: %v", err),
			Suggestion: "brew upgrade yt-dlp",
		}
	}
	res := CheckResult{
		Name:     "yt-dlp",
		Required: true,
		Status:   StatusOK,
		Path:     path,
		Version:  ver,
		Message:  "İndirme motoru hazır.",
	}
	// yt-dlp uses YYYY.MM.DD versioning; warn if older than 2025.10.01 (pre-EJS era)
	if ver < "2025.10.01" {
		res.Status = StatusWarn
		res.Message = "yt-dlp sürümü eski; güncel YouTube JS/PO-Token korumaları için güncelleme önerilir."
		res.Suggestion = "brew upgrade yt-dlp"
	}
	return res
}

func checkFFmpeg(ctx context.Context, bin string) CheckResult {
	path, err := exec.LookPath(bin)
	if err != nil {
		return CheckResult{
			Name:       "ffmpeg",
			Required:   true,
			Status:     StatusMissing,
			Message:    "ffmpeg bulunamadı (video+ses birleştirme, MP4 faststart ve H.264 dönüştürme için gerekli).",
			Suggestion: "brew install ffmpeg",
		}
	}
	ver, _ := runVersion(ctx, path, "-version")
	return CheckResult{
		Name:     "ffmpeg",
		Required: true,
		Status:   StatusOK,
		Path:     path,
		Version:  ver,
		Message:  "Medya birleştirme ve evrensel MP4 işleme hazır.",
	}
}

func checkFFprobe(ctx context.Context, bin string) CheckResult {
	path, err := exec.LookPath(bin)
	if err != nil {
		return CheckResult{
			Name:       "ffprobe",
			Required:   false,
			Status:     StatusMissing,
			Message:    "ffprobe bulunamadı (ffmpeg ile birlikte gelir; kodek doğrulama için kullanılır).",
			Suggestion: "brew install ffmpeg",
		}
	}
	ver, _ := runVersion(ctx, path, "-version")
	return CheckResult{
		Name:     "ffprobe",
		Required: false,
		Status:   StatusOK,
		Path:     path,
		Version:  ver,
		Message:  "Kodek inceleme aracı hazır.",
	}
}

func checkSimple(ctx context.Context, bin string, required bool, verFlag, okMsg, suggestion string) CheckResult {
	path, err := exec.LookPath(bin)
	if err != nil {
		return CheckResult{
			Name:       bin,
			Required:   required,
			Status:     StatusMissing,
			Message:    fmt.Sprintf("%s bulunamadı.", bin),
			Suggestion: suggestion,
		}
	}
	ver, _ := runVersion(ctx, path, verFlag)
	return CheckResult{
		Name:     bin,
		Required: required,
		Status:   StatusOK,
		Path:     path,
		Version:  ver,
		Message:  okMsg,
	}
}

func runVersion(ctx context.Context, path string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, args...)
	procutil.HideWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	line := strings.TrimSpace(out.String())
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	return line, nil
}
