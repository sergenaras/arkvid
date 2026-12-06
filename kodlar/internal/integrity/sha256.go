package integrity

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SumsFileName is the standard sha256sum-compatible manifest stored in every video directory.
const SumsFileName = "SHA256SUMS"

// FileDigest holds the SHA-256 digest and size for a single file inside a video directory.
type FileDigest struct {
	RelPath   string `json:"rel_path"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

// FileVerifyResult reports the outcome of verifying a single archived file.
type FileVerifyResult struct {
	RelPath        string `json:"rel_path"`
	ExpectedSHA256 string `json:"expected_sha256"`
	ActualSHA256   string `json:"actual_sha256,omitempty"`
	SizeBytes      int64  `json:"size_bytes"`
	Status         string `json:"status"` // "ok", "corrupted", "missing"
}

// HashFile computes the lowercase hex SHA-256 digest and byte size of path.
func HashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ComputeDir hashes all regular files inside dir (excluding SHA256SUMS itself).
func ComputeDir(dir string) ([]FileDigest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var digests []FileDigest
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == SumsFileName || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		sum, size, err := HashFile(full)
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", entry.Name(), err)
		}
		digests = append(digests, FileDigest{
			RelPath:   entry.Name(),
			SHA256:    sum,
			SizeBytes: size,
		})
	}
	sort.Slice(digests, func(i, j int) bool {
		return digests[i].RelPath < digests[j].RelPath
	})
	return digests, nil
}

// WriteSums writes a GNU sha256sum-compatible SHA256SUMS file inside dir.
func WriteSums(dir string, digests []FileDigest) error {
	var b strings.Builder
	for _, d := range digests {
		fmt.Fprintf(&b, "%s  %s\n", d.SHA256, d.RelPath)
	}
	tmp := filepath.Join(dir, "."+SumsFileName+".tmp")
	final := filepath.Join(dir, SumsFileName)
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, final)
}

// ReadSums parses a SHA256SUMS file inside dir.
func ReadSums(dir string) ([]FileDigest, error) {
	f, err := os.Open(filepath.Join(dir, SumsFileName))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var digests []FileDigest
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Format: "<64-hex>  <filename>" (or single space)
		parts := strings.SplitN(line, " ", 2)
		if len(parts) != 2 {
			continue
		}
		sum := strings.TrimSpace(parts[0])
		rel := strings.TrimSpace(parts[1])
		rel = strings.TrimPrefix(rel, "*") // binary mode marker in sha256sum
		if len(sum) != 64 || rel == "" {
			continue
		}
		var size int64
		if st, err := os.Stat(filepath.Join(dir, rel)); err == nil {
			size = st.Size()
		}
		digests = append(digests, FileDigest{
			RelPath:   rel,
			SHA256:    strings.ToLower(sum),
			SizeBytes: size,
		})
	}
	return digests, scanner.Err()
}

// VerifyExpected compares expected digests against the files currently in dir.
// Returns the per-file results and an overall status ("ok", "corrupted", or "missing").
func VerifyExpected(dir string, expected []FileDigest) ([]FileVerifyResult, string) {
	results := make([]FileVerifyResult, 0, len(expected))
	overall := "ok"
	for _, exp := range expected {
		full := filepath.Join(dir, exp.RelPath)
		actual, size, err := HashFile(full)
		if err != nil {
			if os.IsNotExist(err) {
				results = append(results, FileVerifyResult{
					RelPath:        exp.RelPath,
					ExpectedSHA256: exp.SHA256,
					Status:         "missing",
				})
				if overall == "ok" {
					overall = "missing"
				}
				continue
			}
			results = append(results, FileVerifyResult{
				RelPath:        exp.RelPath,
				ExpectedSHA256: exp.SHA256,
				Status:         "corrupted",
			})
			overall = "corrupted"
			continue
		}
		if !strings.EqualFold(actual, exp.SHA256) {
			results = append(results, FileVerifyResult{
				RelPath:        exp.RelPath,
				ExpectedSHA256: exp.SHA256,
				ActualSHA256:   actual,
				SizeBytes:      size,
				Status:         "corrupted",
			})
			overall = "corrupted"
			continue
		}
		results = append(results, FileVerifyResult{
			RelPath:        exp.RelPath,
			ExpectedSHA256: exp.SHA256,
			ActualSHA256:   actual,
			SizeBytes:      size,
			Status:         "ok",
		})
	}
	return results, overall
}
