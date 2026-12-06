package updater

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"arkvid/internal/config"
	"arkvid/internal/procutil"
)

// CheckResult describes whether a newer GitHub Release is available for this platform.
type CheckResult struct {
	Repo            string `json:"repo"`
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
	ReleaseURL      string `json:"release_url,omitempty"`
	ReleaseNotes    string `json:"release_notes,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
	AssetName       string `json:"asset_name"`
	AssetURL        string `json:"asset_url,omitempty"`
	AssetSize       int64  `json:"asset_size,omitempty"`
	PortableZipName string `json:"portable_zip_name,omitempty"`
	PortableZipURL  string `json:"portable_zip_url,omitempty"`
	PortableZipSize int64  `json:"portable_zip_size,omitempty"`
	ToolsMissing    bool   `json:"tools_missing"`
	ChecksumsURL    string `json:"checksums_url,omitempty"`
	Message         string `json:"message,omitempty"`
}

// ApplyOptions configures how an update is applied.
type ApplyOptions struct {
	IncludeTools bool `json:"include_tools"`
	Force        bool `json:"force"`
}

// ApplyResult summarizes a completed binary self-update.
type ApplyResult struct {
	Updated         bool   `json:"updated"`
	ToolsUpdated    bool   `json:"tools_updated"`
	OldVersion      string `json:"old_version"`
	NewVersion      string `json:"new_version"`
	SHA256          string `json:"sha256,omitempty"`
	RestartRequired bool   `json:"restart_required"`
	Message         string `json:"message"`
}

// Updater checks GitHub Releases and performs SHA-256 verified self-updates.
type Updater struct {
	Repo       string
	Token      string
	APIBaseURL string
	HTTPClient *http.Client
}

// New creates an Updater configured from environment or defaults.
func New() *Updater {
	repo := strings.TrimSpace(os.Getenv("ARKVID_GITHUB_REPO"))
	if repo == "" {
		repo = config.DefaultGitHubRepo
	}
	return &Updater{
		Repo:       repo,
		Token:      strings.TrimSpace(os.Getenv("ARKVID_GITHUB_TOKEN")),
		APIBaseURL: "https://api.github.com",
		HTTPClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// AssetName returns the expected GitHub Release asset name for (goos, goarch).
func AssetName(goos, goarch string) string {
	name := fmt.Sprintf("arkvid-%s-%s", goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	HTMLURL     string    `json:"html_url"`
	Body        string    `json:"body"`
	PublishedAt string    `json:"published_at"`
	Assets      []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Check queries GitHub Releases for the latest release and compares semver against config.Version.
func (u *Updater) Check(ctx context.Context) (CheckResult, error) {
	assetName := AssetName(runtime.GOOS, runtime.GOARCH)
	res := CheckResult{
		Repo:           u.Repo,
		CurrentVersion: normalizeVersion(config.Version),
		AssetName:      assetName,
	}

	url := fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(u.APIBaseURL, "/"), u.Repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return res, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "arkvid/"+res.CurrentVersion)
	if u.Token != "" {
		req.Header.Set("Authorization", "Bearer "+u.Token)
	}

	resp, err := u.HTTPClient.Do(req)
	if err != nil {
		return res, fmt.Errorf("GitHub'a ulaşılamadı (çevrimdışı olabilirsiniz): %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		res.LatestVersion = res.CurrentVersion
		res.Message = "Henüz yayınlanmış bir GitHub sürümü bulunamadı."
		return res, nil
	}
	if resp.StatusCode != http.StatusOK {
		return res, fmt.Errorf("GitHub API hatası: HTTP %d", resp.StatusCode)
	}

	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel); err != nil {
		return res, fmt.Errorf("sürüm bilgisi okunamadı: %w", err)
	}

	res.LatestVersion = normalizeVersion(rel.TagName)
	res.ReleaseURL = rel.HTMLURL
	res.ReleaseNotes = strings.TrimSpace(rel.Body)
	res.PublishedAt = rel.PublishedAt

	portableName := ""
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		portableName = "arkvid-windows-amd64-portable.zip"
		res.ToolsMissing = areWindowsToolsMissing()
	}

	for _, a := range rel.Assets {
		switch a.Name {
		case assetName:
			res.AssetURL = a.BrowserDownloadURL
			res.AssetSize = a.Size
		case portableName:
			if portableName != "" {
				res.PortableZipName = a.Name
				res.PortableZipURL = a.BrowserDownloadURL
				res.PortableZipSize = a.Size
			}
		case "SHA256SUMS":
			res.ChecksumsURL = a.BrowserDownloadURL
		}
	}

	if CompareSemver(res.CurrentVersion, res.LatestVersion) < 0 {
		res.UpdateAvailable = true
		res.Message = fmt.Sprintf("Yeni sürüm mevcut: v%s (mevcut: v%s)", res.LatestVersion, res.CurrentVersion)
	} else if res.ToolsMissing && res.PortableZipURL != "" {
		res.UpdateAvailable = true
		res.Message = fmt.Sprintf("Sürüm güncel (v%s) ancak yardımcı araçlar (tools/) eksik — GitHub paketinden kurulabilir.", res.CurrentVersion)
	} else {
		res.Message = fmt.Sprintf("En güncel sürümü kullanıyorsunuz (v%s)", res.CurrentVersion)
	}
	return res, nil
}

// Apply downloads the latest release binary, verifies its SHA-256 against SHA256SUMS,
// and atomically replaces the currently running executable.
func (u *Updater) Apply(ctx context.Context) (ApplyResult, error) {
	return u.ApplyWithOptions(ctx, ApplyOptions{})
}

// ApplyWithOptions applies the latest GitHub Release; on Windows it can also extract
// and update the bundled tools/ folder from arkvid-windows-amd64-portable.zip when
// IncludeTools is true or tools/ is missing.
func (u *Updater) ApplyWithOptions(ctx context.Context, opts ApplyOptions) (ApplyResult, error) {
	chk, err := u.Check(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	if !chk.UpdateAvailable && !opts.Force && !(opts.IncludeTools && chk.PortableZipURL != "") {
		return ApplyResult{
			Updated:    false,
			OldVersion: chk.CurrentVersion,
			NewVersion: chk.LatestVersion,
			Message:    chk.Message,
		}, nil
	}
	if chk.ChecksumsURL == "" {
		return ApplyResult{}, fmt.Errorf("v%s sürümünde SHA256SUMS doğrulama dosyası eksik; güvenlik nedeniyle güncelleme durduruldu", chk.LatestVersion)
	}

	exePath, err := os.Executable()
	if err != nil {
		return ApplyResult{}, fmt.Errorf("çalışan dosya yolu alınamadı: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	exeDir := filepath.Dir(exePath)

	// Full portable ZIP path (Windows with missing tools or explicit IncludeTools)
	if chk.PortableZipURL != "" && (opts.IncludeTools || chk.ToolsMissing) {
		expectedHash, err := u.fetchExpectedSHA256(ctx, chk.ChecksumsURL, chk.PortableZipName)
		if err != nil {
			return ApplyResult{}, err
		}
		tmpZip := filepath.Join(exeDir, ".arkvid-portable.tmp.zip")
		_ = os.Remove(tmpZip)
		defer os.Remove(tmpZip)

		actualHash, err := u.downloadAndHash(ctx, chk.PortableZipURL, tmpZip)
		if err != nil {
			return ApplyResult{}, err
		}
		if !strings.EqualFold(actualHash, expectedHash) {
			return ApplyResult{}, fmt.Errorf("SHA-256 doğrulama hatası! Beklenen: %s, İndirilen: %s", expectedHash, actualHash)
		}

		tmpExe := filepath.Join(exeDir, ".arkvid-update.tmp")
		_ = os.Remove(tmpExe)
		if err := extractPortableZip(tmpZip, exeDir, tmpExe); err != nil {
			_ = os.Remove(tmpExe)
			return ApplyResult{}, err
		}
		if err := replaceExecutable(exePath, tmpExe); err != nil {
			_ = os.Remove(tmpExe)
			return ApplyResult{}, fmt.Errorf("arkvid.exe güncellenemedi: %w", err)
		}
		return ApplyResult{
			Updated:         true,
			ToolsUpdated:    true,
			OldVersion:      chk.CurrentVersion,
			NewVersion:      chk.LatestVersion,
			SHA256:          actualHash,
			RestartRequired: true,
			Message:         fmt.Sprintf("v%s → v%s + tüm yardımcı araçlar (tools/) güncellendi (SHA-256 doğrulandı).", chk.CurrentVersion, chk.LatestVersion),
		}, nil
	}

	// Standard single-binary update path
	if chk.AssetURL == "" {
		return ApplyResult{}, fmt.Errorf("v%s sürümünde bu platform (%s) için derlenmiş dosya bulunamadı", chk.LatestVersion, chk.AssetName)
	}

	expectedHash, err := u.fetchExpectedSHA256(ctx, chk.ChecksumsURL, chk.AssetName)
	if err != nil {
		return ApplyResult{}, err
	}

	tmpPath := filepath.Join(exeDir, ".arkvid-update.tmp")
	_ = os.Remove(tmpPath)

	actualHash, err := u.downloadAndHash(ctx, chk.AssetURL, tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return ApplyResult{}, err
	}

	if !strings.EqualFold(actualHash, expectedHash) {
		_ = os.Remove(tmpPath)
		return ApplyResult{}, fmt.Errorf("SHA-256 doğrulama hatası! Beklenen: %s, İndirilen: %s", expectedHash, actualHash)
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			_ = os.Remove(tmpPath)
			return ApplyResult{}, err
		}
	}

	if err := replaceExecutable(exePath, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return ApplyResult{}, fmt.Errorf("ikili dosya güncellenemedi: %w", err)
	}

	return ApplyResult{
		Updated:         true,
		OldVersion:      chk.CurrentVersion,
		NewVersion:      chk.LatestVersion,
		SHA256:          actualHash,
		RestartRequired: true,
		Message:         fmt.Sprintf("v%s → v%s güncellendi (SHA-256 doğrulandı).", chk.CurrentVersion, chk.LatestVersion),
	}, nil
}

// UpdateYTDLP downloads the latest official yt-dlp binary into <exe_dir>/tools/
// so YouTube extractor updates work in one click without reinstalling the app.
func (u *Updater) UpdateYTDLP(ctx context.Context) (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	toolsDir := filepath.Join(filepath.Dir(exePath), "tools")
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		return "", err
	}

	dlURL := "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp"
	fileName := "yt-dlp"
	if runtime.GOOS == "windows" {
		dlURL = "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe"
		fileName = "yt-dlp.exe"
	}

	dst := filepath.Join(toolsDir, fileName)
	tmp := dst + ".tmp"
	_ = os.Remove(tmp)

	if _, err := u.downloadAndHash(ctx, dlURL, tmp); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmp, 0o755)
	}
	if err := replaceExecutable(dst, tmp); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}

	// Read new version
	vctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(vctx, dst, "--version")
	procutil.HideWindow(cmd)
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out)), nil
}

func areWindowsToolsMissing() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	toolsDir := filepath.Join(filepath.Dir(exe), "tools")
	for _, f := range []string{"yt-dlp.exe", "ffmpeg.exe"} {
		if _, err := os.Stat(filepath.Join(toolsDir, f)); err != nil {
			return true
		}
	}
	return false
}

func extractPortableZip(zipPath, exeDir, tmpExeOut string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("ZIP açılamadı: %w", err)
	}
	defer zr.Close()

	toolsDir := filepath.Join(exeDir, "tools")
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		return err
	}

	foundExe := false
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		norm := filepath.ToSlash(filepath.Clean(f.Name))
		if strings.Contains(norm, "..") {
			continue
		}

		// Extract arkvid.exe to tmpExeOut
		if strings.HasSuffix(norm, "/arkvid.exe") || norm == "arkvid.exe" {
			if err := extractZipFile(f, tmpExeOut); err != nil {
				return err
			}
			foundExe = true
			continue
		}

		// Extract anything inside .../tools/<name> directly into <exeDir>/tools/<name>
		if idx := strings.Index(norm, "/tools/"); idx >= 0 {
			rel := norm[idx+len("/tools/"):]
			if rel == "" || strings.Contains(rel, "/") {
				continue
			}
			dst := filepath.Join(toolsDir, rel)
			tmp := dst + ".tmp"
			if err := extractZipFile(f, tmp); err != nil {
				_ = os.Remove(tmp)
				return err
			}
			_ = replaceExecutable(dst, tmp)
		}
	}
	if !foundExe {
		return fmt.Errorf("ZIP paketi içinde arkvid.exe bulunamadı")
	}
	return nil
}

func extractZipFile(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func (u *Updater) fetchExpectedSHA256(ctx context.Context, sumsURL, targetAsset string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "arkvid/"+normalizeVersion(config.Version))
	if u.Token != "" {
		req.Header.Set("Authorization", "Bearer "+u.Token)
	}
	resp, err := u.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("SHA256SUMS indirilemedi: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("SHA256SUMS HTTP hatası: %d", resp.StatusCode)
	}
	return ParseSHA256Sums(resp.Body, targetAsset)
}

// ParseSHA256Sums locates the SHA-256 hex digest for targetAsset in a standard SHA256SUMS file.
func ParseSHA256Sums(r io.Reader, targetAsset string) (string, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		name := filepath.Base(strings.TrimPrefix(strings.TrimSpace(fields[1]), "*"))
		if name == targetAsset && len(sum) == 64 {
			return sum, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("SHA256SUMS içinde %s bulunamadı", targetAsset)
}

func (u *Updater) downloadAndHash(ctx context.Context, downloadURL, dstPath string) (string, error) {
	dlClient := &http.Client{Timeout: 5 * time.Minute}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "arkvid/"+normalizeVersion(config.Version))
	if u.Token != "" {
		req.Header.Set("Authorization", "Bearer "+u.Token)
	}
	resp, err := dlClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("yeni sürüm indirilemedi: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("dosya indirme HTTP hatası: %d", resp.StatusCode)
	}

	f, err := os.Create(dstPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func replaceExecutable(exePath, tmpPath string) error {
	if runtime.GOOS == "windows" {
		oldPath := exePath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(exePath, oldPath); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			// Roll back if moving the new binary fails
			_ = os.Rename(oldPath, exePath)
			return err
		}
		return nil
	}
	return os.Rename(tmpPath, exePath)
}

// CleanupOldBinary removes leftover .old executables from a previous Windows self-update.
func CleanupOldBinary() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	_ = os.Remove(exe + ".old")
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	return v
}

// CompareSemver returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareSemver(a, b string) int {
	pa := parseSemverParts(a)
	pb := parseSemverParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

func parseSemverParts(v string) [3]int {
	v = normalizeVersion(v)
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		out[i] = n
	}
	return out
}
