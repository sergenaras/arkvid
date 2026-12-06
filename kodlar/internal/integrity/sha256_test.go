package integrity

import (
	"os"
	"path/filepath"
	"testing"
)

func TestComputeWriteAndVerifyCorruption(t *testing.T) {
	dir := t.TempDir()
	vidPath := filepath.Join(dir, "video.mp4")
	infoPath := filepath.Join(dir, "info.json")
	if err := os.WriteFile(vidPath, []byte("hello survival video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(infoPath, []byte(`{"id":"test"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	digests, err := ComputeDir(dir)
	if err != nil {
		t.Fatalf("ComputeDir: %v", err)
	}
	if len(digests) != 2 {
		t.Fatalf("expected 2 digests, got %d", len(digests))
	}
	if err := WriteSums(dir, digests); err != nil {
		t.Fatalf("WriteSums: %v", err)
	}

	readBack, err := ReadSums(dir)
	if err != nil {
		t.Fatalf("ReadSums: %v", err)
	}
	res, status := VerifyExpected(dir, readBack)
	if status != "ok" || len(res) != 2 {
		t.Fatalf("expected ok, got %s (%+v)", status, res)
	}

	// Simulate 1-byte bit rot
	if err := os.WriteFile(vidPath, []byte("hello survival videX"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, status = VerifyExpected(dir, readBack)
	if status != "corrupted" {
		t.Fatalf("expected corrupted, got %s (%+v)", status, res)
	}

	// Simulate missing file
	_ = os.Remove(infoPath)
	res, status = VerifyExpected(dir, readBack)
	if status != "corrupted" {
		t.Fatalf("expected corrupted when one corrupted + one missing, got %s", status)
	}
	var sawMissing, sawCorrupted bool
	for _, r := range res {
		if r.RelPath == "info.json" && r.Status == "missing" {
			sawMissing = true
		}
		if r.RelPath == "video.mp4" && r.Status == "corrupted" {
			sawCorrupted = true
		}
	}
	if !sawMissing || !sawCorrupted {
		t.Fatalf("expected both missing and corrupted statuses: %+v", res)
	}
}
