package subtitle

import (
	"strings"
	"testing"
)

func TestParseVTTAndRollingDedup(t *testing.T) {
	sample := `WEBVTT
Kind: captions
Language: tr

00:00:01.000 --> 00:00:03.500 align:start position:0%
<c>Doğada</c><00:00:01.500><c> suyu</c><00:00:02.000><c> süzmek</c>

00:00:03.500 --> 00:00:03.550
Doğada suyu süzmek

00:00:03.550 --> 00:00:06.200
Doğada suyu süzmek
ve kaynatmak çok önemlidir &amp; gereklidir.

00:00:06.200 --> 00:00:09.000
ve kaynatmak çok önemlidir &amp; gereklidir.
`
	cues, err := ParseVTT(strings.NewReader(sample))
	if err != nil {
		t.Fatalf("ParseVTT: %v", err)
	}
	if len(cues) != 2 {
		t.Fatalf("expected 2 deduplicated cues, got %d: %+v", len(cues), cues)
	}
	if cues[0].Text != "Doğada suyu süzmek" || cues[0].StartSec != 1.0 {
		t.Fatalf("unexpected cue[0]: %+v", cues[0])
	}
	if cues[1].Text != "ve kaynatmak çok önemlidir & gereklidir." {
		t.Fatalf("unexpected cue[1]: %+v", cues[1])
	}
}
