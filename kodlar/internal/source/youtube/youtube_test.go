package youtube

import (
	"encoding/json"
	"testing"

	"arkvid/internal/config"
)

func TestCanHandleYouTubeURLs(t *testing.T) {
	a := New(config.Default())
	valid := []string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://youtu.be/dQw4w9WgXcQ",
		"https://m.youtube.com/playlist?list=PL123",
		"https://youtube.com/@somechannel",
		"https://music.youtube.com/watch?v=abc",
	}
	for _, u := range valid {
		if !a.CanHandle(u) {
			t.Errorf("expected CanHandle(%q) == true", u)
		}
	}
	invalid := []string{
		"https://vimeo.com/12345",
		"https://example.com/youtube.com",
		"not-a-url",
	}
	for _, u := range invalid {
		if a.CanHandle(u) {
			t.Errorf("expected CanHandle(%q) == false", u)
		}
	}
}

func TestSelectSubtitleLanguagesPriority(t *testing.T) {
	meta := YTInfoJSON{
		Language: "de-DE",
		Subtitles: map[string]json.RawMessage{
			"en-US": json.RawMessage(`[]`),
			"de":    json.RawMessage(`[]`),
		},
		AutomaticCaptions: map[string]json.RawMessage{
			"tr":    json.RawMessage(`[]`),
			"en":    json.RawMessage(`[]`),
			"de-DE": json.RawMessage(`[]`),
		},
	}

	manual, auto := selectSubtitleLanguages(meta)
	// Expected: en-US and de from manual; tr from auto fallback (since tr has no manual sub)
	if len(manual) != 2 || manual[0] != "en-US" || manual[1] != "de" {
		t.Fatalf("unexpected manual langs: %v", manual)
	}
	if len(auto) != 1 || auto[0] != "tr" {
		t.Fatalf("unexpected auto langs: %v", auto)
	}
}

func TestProgressLineRegex(t *testing.T) {
	line := "[download]  47.3% of   18.42MiB at    3.54MiB/s ETA 00:02"
	m := progressLineRe.FindStringSubmatch(line)
	if len(m) < 4 {
		t.Fatalf("expected match, got %v", m)
	}
	if m[1] != "47.3" || m[2] != "3.54MiB/s" || m[3] != "00:02" {
		t.Fatalf("unexpected groups: %v", m)
	}
}
