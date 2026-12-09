package store

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// BlobDir holds the content-addressed blobs that PutLinked keys share.
const BlobDir = "blobs"

// PutLinked is Put with deduplication: the content is stored once under
// BlobDir by its SHA-256 and hard-linked at key, or copied there where hard
// links are unsupported. Linked keys share one file, so stored files must
// only be replaced, never modified in place; Local itself always publishes
// new files. Call GCBlobs after removing keys to reclaim unlinked content.
func (s *Local) PutLinked(key string, src io.Reader, options PutOptions) (Metadata, error) {
	return s.put(key, src, options, true)
}

func (s *Local) publishBlob(root *os.Root, tmp, key, sum string) error {
	blob := filepath.Join(BlobDir, sum[:2], sum)
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	if err := root.MkdirAll(filepath.Dir(blob), 0o700); err != nil {
		return err
	}
	if _, err := root.Lstat(blob); errors.Is(err, fs.ErrNotExist) {
		if err := root.Rename(tmp, blob); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if err := root.Remove(tmp); err != nil {
		return err
	}
	// Reuse the unique staging name for the link so key is replaced atomically.
	if err := root.Link(blob, tmp); err != nil {
		if err := copyFile(root, blob, tmp); err != nil {
			return err
		}
	}
	return root.Rename(tmp, key)
}

func copyFile(root *os.Root, src, dst string) error {
	in, err := root.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := root.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// GCBlobs removes blobs that no key links to and returns their keys; with
// dryRun it only reports them. Blobs are kept where the platform does not
// report hard-link counts.
func (s *Local) GCBlobs(dryRun bool) ([]string, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	var stale []string
	err = fs.WalkDir(root.FS(), BlobDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == BlobDir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		key := filepath.FromSlash(path)
		info, err := root.Lstat(key)
		if err != nil {
			return err
		}
		if n, ok := linkCount(info); !ok || n > 1 {
			return nil
		}
		stale = append(stale, key)
		if dryRun {
			return nil
		}
		return root.Remove(key)
	})
	return stale, err
}
