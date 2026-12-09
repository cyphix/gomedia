package store_test

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/cyphix/gomedia/store"
)

func TestResumableUpload(t *testing.T) {
	s, err := store.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUpload("alice", 10, map[string]string{"name": "clip.bin"})
	if err != nil {
		t.Fatal(err)
	}
	unlock := s.LockUpload(u.ID)
	defer unlock()
	if _, err := s.GetUpload("bob", u.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("other owner: %v", err)
	}
	for _, id := range []string{"../x", strings.Repeat("A", 32)} {
		if _, err := s.GetUpload("alice", id); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("GetUpload(%q): %v", id, err)
		}
	}
	if err := s.AppendUpload(u, 0, strings.NewReader("hello"), 1<<10); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendUpload(u, 0, strings.NewReader("again"), 1<<10); !errors.Is(err, store.ErrOffsetMismatch) {
		t.Fatalf("stale offset: %v", err)
	}
	// A failed chunk leaves no stray bytes behind.
	failing := io.MultiReader(strings.NewReader("xx"), iotest.ErrReader(errors.New("boom")))
	if err := s.AppendUpload(u, 5, failing, 1<<10); err == nil {
		t.Fatal("failing chunk succeeded")
	}
	if err := s.AppendUpload(u, 5, strings.NewReader("world!"), 1<<10); !errors.Is(err, store.ErrTooLarge) {
		t.Fatalf("over declared size: %v", err)
	}

	resumed, err := s.GetUpload("alice", u.ID)
	if err != nil || resumed.Offset != 5 {
		t.Fatalf("resumed = %+v, %v", resumed, err)
	}
	var meta map[string]string
	if err := json.Unmarshal(resumed.Meta, &meta); err != nil || meta["name"] != "clip.bin" {
		t.Fatalf("meta = %s, %v", resumed.Meta, err)
	}
	if err := s.AppendUpload(resumed, 5, strings.NewReader("world"), 1<<10); err != nil {
		t.Fatal(err)
	}
	f, err := s.OpenUpload(resumed)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(b) != "helloworld" {
		t.Fatalf("data = %q, %v", b, err)
	}
	if err := s.DeleteUpload(resumed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetUpload("alice", u.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestAppendUploadMaxBytes(t *testing.T) {
	s, err := store.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUpload("alice", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendUpload(u, 0, strings.NewReader("abcd"), 3); !errors.Is(err, store.ErrTooLarge) {
		t.Fatalf("over max: %v", err)
	}
	if err := s.AppendUpload(u, 0, strings.NewReader("abc"), 3); err != nil || u.Offset != 3 {
		t.Fatalf("at max: offset %d, %v", u.Offset, err)
	}
	f, err := s.OpenUpload(u)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestGCUploads(t *testing.T) {
	dir := t.TempDir()
	s, err := store.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stale, err := s.GCUploads(time.Hour, false); err != nil || len(stale) != 0 {
		t.Fatalf("empty GC = %v, %v", stale, err)
	}
	old, err := s.CreateUpload("alice", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.CreateUpload("alice", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Age the old upload's state on disk.
	state := filepath.Join(dir, store.UploadDir, old.ID, "state.json")
	b, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	raw["updated_at"] = time.Now().Add(-2 * time.Hour)
	if b, err = json.Marshal(raw); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, b, 0o600); err != nil {
		t.Fatal(err)
	}

	want := []string{filepath.Join(store.UploadDir, old.ID)}
	if stale, err := s.GCUploads(time.Hour, true); err != nil || !slices.Equal(stale, want) {
		t.Fatalf("dry run = %v, %v", stale, err)
	}
	if _, err := s.GetUpload("alice", old.ID); err != nil {
		t.Fatalf("dry run removed upload: %v", err)
	}
	if stale, err := s.GCUploads(time.Hour, false); err != nil || !slices.Equal(stale, want) {
		t.Fatalf("GC = %v, %v", stale, err)
	}
	if _, err := s.GetUpload("alice", old.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale upload survived: %v", err)
	}
	if _, err := s.GetUpload("alice", fresh.ID); err != nil {
		t.Fatalf("fresh upload removed: %v", err)
	}
}
