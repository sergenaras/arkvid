package updater

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"arkvid/internal/config"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.3.0", "0.3.0", 0},
		{"v0.3.0", "0.3.1", -1},
		{"0.3.10", "0.3.2", 1},
		{"1.0.0", "0.9.9", 1},
		{"0.3.0-rc1", "0.3.0", 0},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseSHA256Sums(t *testing.T) {
	sums := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  arkvid-darwin-arm64\n" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb  *arkvid-windows-amd64.exe\n"
	got, err := ParseSHA256Sums(strings.NewReader(sums), "arkvid-windows-amd64.exe")
	if err != nil || got != strings.Repeat("b", 64) {
		t.Fatalf("ParseSHA256Sums got %q (%v)", got, err)
	}
}

func TestCheckAgainstMockGitHubAPI(t *testing.T) {
	asset := AssetName(runtime.GOOS, runtime.GOARCH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ghRelease{
			TagName: "v9.9.9",
			HTMLURL: "https://github.com/sergenaras/arkvid/releases/tag/v9.9.9",
			Body:    "Yeni özellikler",
			Assets: []ghAsset{
				{Name: asset, Size: 12345, BrowserDownloadURL: "https://example.com/" + asset},
				{Name: "SHA256SUMS", Size: 200, BrowserDownloadURL: "https://example.com/SHA256SUMS"},
			},
		})
	}))
	defer srv.Close()

	u := New()
	u.APIBaseURL = srv.URL
	u.HTTPClient = srv.Client()

	res, err := u.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !res.UpdateAvailable || res.LatestVersion != "9.9.9" || res.CurrentVersion != config.Version {
		t.Fatalf("unexpected check result: %+v", res)
	}
	if res.AssetURL == "" || res.ChecksumsURL == "" {
		t.Fatalf("expected asset & checksum URLs, got %+v", res)
	}
}
