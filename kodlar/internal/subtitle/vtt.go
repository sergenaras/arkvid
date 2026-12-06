package subtitle

import (
	"bufio"
	"html"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Cue represents a single cleaned subtitle cue with timestamps in seconds.
type Cue struct {
	StartSec float64
	EndSec   float64
	Text     string
}

var (
	tagRegex       = regexp.MustCompile(`<[^>]+>`)
	multiSpaceRe   = regexp.MustCompile(`\s+`)
	srtTimeLineRe  = regexp.MustCompile(`^(\d{1,2}:\d{2}:\d{2}),(\d{3})\s*-->\s*(\d{1,2}:\d{2}:\d{2}),(\d{3})(.*)$`)
	timeArrowSplit = "-->"
)

// EnsureVTT normalizes raw WebVTT or SubRip (SRT) subtitle text into valid WebVTT.
func EnsureVTT(raw string) string {
	s := strings.TrimPrefix(raw, "\uFEFF") // strip UTF-8 BOM
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "WEBVTT") {
		return trimmed + "\n"
	}

	// Convert SRT timestamps (comma decimals) and strip numeric cue sequence lines if needed.
	lines := strings.Split(trimmed, "\n")
	out := make([]string, 0, len(lines)+2)
	out = append(out, "WEBVTT", "")
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if m := srtTimeLineRe.FindStringSubmatch(t); len(m) == 6 {
			out = append(out, m[1]+"."+m[2]+" --> "+m[3]+"."+m[4]+m[5])
		} else {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n") + "\n"
}

// ParseVTTFile parses a WebVTT file on disk and deduplicates rolling captions.
func ParseVTTFile(path string) ([]Cue, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseVTT(f)
}

// ParseVTT parses WebVTT content into timestamped cues, stripping inline tags
// and collapsing YouTube's overlapping rolling auto-caption lines.
func ParseVTT(r io.Reader) ([]Cue, error) {
	scanner := bufio.NewScanner(r)
	// Allow long cue lines up to 1MB.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var raw []Cue
	var inCue bool
	var cur Cue
	var lines []string

	flush := func() {
		if !inCue {
			return
		}
		text := cleanCueText(lines)
		if text != "" {
			cur.Text = text
			raw = append(raw, cur)
		}
		inCue = false
		lines = nil
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r\n")
		trimmed := strings.TrimSpace(line)

		if trimmed == "" {
			flush()
			continue
		}

		// Skip WEBVTT header / metadata / NOTE blocks.
		if !inCue {
			if strings.HasPrefix(trimmed, "WEBVTT") ||
				strings.HasPrefix(trimmed, "Kind:") ||
				strings.HasPrefix(trimmed, "Language:") ||
				strings.HasPrefix(trimmed, "STYLE") ||
				strings.HasPrefix(trimmed, "NOTE") {
				continue
			}
		}

		if strings.Contains(trimmed, timeArrowSplit) {
			flush()
			start, end, ok := parseTimestampLine(trimmed)
			if ok {
				inCue = true
				cur = Cue{StartSec: start, EndSec: end}
				lines = nil
			}
			continue
		}

		if inCue {
			lines = append(lines, trimmed)
		}
	}
	flush()

	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return deduplicateRollingCues(raw), nil
}

func parseTimestampLine(line string) (float64, float64, bool) {
	idx := strings.Index(line, timeArrowSplit)
	if idx < 0 {
		return 0, 0, false
	}
	left := strings.TrimSpace(line[:idx])
	right := strings.TrimSpace(line[idx+len(timeArrowSplit):])
	// Strip WebVTT cue settings after end timestamp (e.g. "align:start position:0%").
	if sp := strings.IndexAny(right, " \t"); sp >= 0 {
		right = right[:sp]
	}
	start, ok1 := parseVTTTime(left)
	end, ok2 := parseVTTTime(right)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return start, end, true
}

func parseVTTTime(s string) (float64, bool) {
	s = strings.ReplaceAll(s, ",", ".")
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var hours, mins float64
	var secs float64
	var err error
	if len(parts) == 3 {
		hours, err = strconv.ParseFloat(parts[0], 64)
		if err != nil {
			return 0, false
		}
		mins, err = strconv.ParseFloat(parts[1], 64)
		if err != nil {
			return 0, false
		}
		secs, err = strconv.ParseFloat(parts[2], 64)
		if err != nil {
			return 0, false
		}
	} else {
		mins, err = strconv.ParseFloat(parts[0], 64)
		if err != nil {
			return 0, false
		}
		secs, err = strconv.ParseFloat(parts[1], 64)
		if err != nil {
			return 0, false
		}
	}
	return hours*3600 + mins*60 + secs, true
}

func cleanCueText(lines []string) string {
	cleaned := make([]string, 0, len(lines))
	for _, l := range lines {
		noTags := tagRegex.ReplaceAllString(l, "")
		unesc := html.UnescapeString(noTags)
		norm := strings.TrimSpace(multiSpaceRe.ReplaceAllString(unesc, " "))
		if norm == "" {
			continue
		}
		// Skip duplicate consecutive lines within the same cue block.
		if len(cleaned) > 0 && cleaned[len(cleaned)-1] == norm {
			continue
		}
		cleaned = append(cleaned, norm)
	}
	return strings.Join(cleaned, " ")
}

// deduplicateRollingCues cleans YouTube auto-generated VTT cues where cue N+1
// repeats the suffix/text of cue N and appends the next spoken words.
func deduplicateRollingCues(in []Cue) []Cue {
	if len(in) == 0 {
		return nil
	}
	out := make([]Cue, 0, len(in))
	for _, c := range in {
		if len(out) == 0 {
			out = append(out, c)
			continue
		}
		prev := &out[len(out)-1]
		// Exact duplicate
		if strings.EqualFold(c.Text, prev.Text) {
			if c.EndSec > prev.EndSec {
				prev.EndSec = c.EndSec
			}
			continue
		}
		// If current cue starts with the entire previous cue text, strip the overlap
		// (very common in YouTube rolling auto-subs).
		if strings.HasPrefix(c.Text, prev.Text+" ") {
			diff := strings.TrimSpace(strings.TrimPrefix(c.Text, prev.Text))
			if diff == "" {
				continue
			}
			// If previous cue was a tiny transient rollup (<0.15s), replace it with full text
			if prev.EndSec-prev.StartSec < 0.15 {
				prev.Text = c.Text
				prev.EndSec = c.EndSec
				continue
			}
			c.Text = diff
		}
		// If previous cue text ends with the current cue text completely, skip duplicate tail
		if strings.HasSuffix(prev.Text, " "+c.Text) && c.StartSec-prev.StartSec < 5.0 {
			continue
		}
		out = append(out, c)
	}
	return out
}

// LanguageLabel returns a human-readable display label for common BCP-47 language codes.
func LanguageLabel(code string, isAuto bool) string {
	base := strings.ToLower(strings.Split(code, "-")[0])
	names := map[string]string{
		"tr": "Türkçe",
		"en": "English",
		"de": "Deutsch",
		"fr": "Français",
		"es": "Español",
		"ar": "العربية",
		"ru": "Русский",
		"ja": "日本語",
		"ko": "한국어",
		"zh": "中文",
		"it": "Italiano",
		"pt": "Português",
		"nl": "Nederlands",
		"pl": "Polski",
		"uk": "Українська",
		"fa": "فارسی",
		"hi": "हिन्दी",
	}
	label, ok := names[base]
	if !ok {
		label = strings.ToUpper(code)
	}
	if isAuto {
		return label + " (Oto)"
	}
	return label
}
