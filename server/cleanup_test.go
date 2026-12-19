package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanConvFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"conv-1", "conv-2", "conv-3", "notes.txt"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	alive := map[int64]bool{1: true, 3: true}
	got := scanConvFiles(dir, alive, "")
	if got.entry.Count != 1 || len(got.paths) != 1 || filepath.Base(got.paths[0]) != "conv-2" {
		t.Fatalf("want only conv-2 as orphan, got %+v", got)
	}
}

func TestScanConvTranscripts(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"conv-7.jsonl", "conv-8.jsonl", "readme.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := scanConvFiles(dir, map[int64]bool{7: true}, ".jsonl")
	if got.entry.Count != 1 || filepath.Base(got.paths[0]) != "conv-8.jsonl" {
		t.Fatalf("want only conv-8.jsonl, got %+v", got)
	}
}

func TestScanTaskDirsAndArchives(t *testing.T) {
	tasks := t.TempDir()
	for _, name := range []string{"11", "12", "not-a-task"} {
		if err := os.MkdirAll(filepath.Join(tasks, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := scanTaskDirs(tasks, map[int64]bool{11: true})
	if got.entry.Count != 1 || filepath.Base(got.paths[0]) != "12" {
		t.Fatalf("want only task 12, got %+v", got)
	}

	arch := t.TempDir()
	for _, name := range []string{"task-11-1.tar.zst", "task-12-4.tar.zst", "task-12-5.tar.zst", "junk.txt"} {
		if err := os.WriteFile(filepath.Join(arch, name), []byte("payload"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got = scanArchives(arch, map[int64]bool{11: true})
	if got.entry.Count != 2 {
		t.Fatalf("want 2 orphan archives, got %+v", got)
	}
}

func TestScanStaleRespectsAge(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.bin")
	fresh := filepath.Join(dir, "fresh.bin")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("abcd"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	got := scanStale(dir, junkStage, "缓存", "测试")
	if got.entry.Count != 1 || filepath.Base(got.paths[0]) != "old.bin" {
		t.Fatalf("want only old.bin, got %+v", got)
	}
	if got.entry.Bytes != 4 {
		t.Fatalf("want 4 bytes, got %d", got.entry.Bytes)
	}
}
