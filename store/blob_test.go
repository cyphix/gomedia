package store_test

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cyphix/gomedia/store"
)

func putLinked(t *testing.T, s *store.Local, key, payload string) store.Metadata {
	t.Helper()
	m, err := s.PutLinked(key, strings.NewReader(payload), store.PutOptions{MaxBytes: 1 << 10})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func readKey(t *testing.T, s *store.Local, key string) string {
	t.Helper()
	f, err := s.Open(key)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPutLinkedDeduplicatesAndGC(t *testing.T) {
	dir := t.TempDir()
	s, err := store.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := putLinked(t, s, "a/one", "same bytes")
	putLinked(t, s, "b/two", "same bytes")
	blob := filepath.Join(store.BlobDir, m.SHA256[:2], m.SHA256)
	one, err := os.Stat(filepath.Join(dir, "a/one"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := os.Stat(filepath.Join(dir, blob))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(one, stored) {
		t.Fatal("key is not linked to its blob")
	}
	if got := readKey(t, s, "b/two"); got != "same bytes" {
		t.Fatalf("b/two = %q", got)
	}

	// Replacing one key leaves the shared blob and the other key intact.
	putLinked(t, s, "a/one", "new bytes")
	if got := readKey(t, s, "b/two"); got != "same bytes" {
		t.Fatalf("b/two after replace = %q", got)
	}
	if stale, err := s.GCBlobs(false); err != nil || len(stale) != 0 {
		t.Fatalf("GC with linked blobs = %v, %v", stale, err)
	}

	if err := s.RemoveAll("b"); err != nil {
		t.Fatal(err)
	}
	stale, err := s.GCBlobs(true)
	if err != nil || !slices.Equal(stale, []string{blob}) {
		t.Fatalf("dry run = %v, %v", stale, err)
	}
	if _, err := os.Stat(filepath.Join(dir, blob)); err != nil {
		t.Fatalf("dry run removed blob: %v", err)
	}
	if stale, err = s.GCBlobs(false); err != nil || !slices.Equal(stale, []string{blob}) {
		t.Fatalf("GC = %v, %v", stale, err)
	}
	if _, err := os.Stat(filepath.Join(dir, blob)); !os.IsNotExist(err) {
		t.Fatalf("blob survived GC: %v", err)
	}
	if got := readKey(t, s, "a/one"); got != "new bytes" {
		t.Fatalf("a/one after GC = %q", got)
	}
}

func TestGCBlobsWithoutBlobs(t *testing.T) {
	s, err := store.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if stale, err := s.GCBlobs(false); err != nil || len(stale) != 0 {
		t.Fatalf("GC = %v, %v", stale, err)
	}
}

func TestReservedKeys(t *testing.T) {
	s, err := store.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{store.BlobDir, filepath.Join(store.BlobDir, "aa", "x"), filepath.Join("BLOBS", "x"), ".tmp", filepath.Join(store.UploadDir, "x")} {
		if _, err := s.Put(key, strings.NewReader("x"), store.PutOptions{MaxBytes: 1}); err == nil {
			t.Errorf("Put(%q) succeeded", key)
		}
		if err := s.Write(key, func(w io.Writer) error { return nil }); err == nil {
			t.Errorf("Write(%q) succeeded", key)
		}
	}
	if !store.IsUploadKey(filepath.Join(store.UploadDir, "x")) || store.IsUploadKey("uploads/x") {
		t.Fatal("IsUploadKey misclassified keys")
	}
}
