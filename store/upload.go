package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// UploadDir holds the state and assembled bytes of resumable uploads.
const UploadDir = ".tmp" + string(filepath.Separator) + "uploads"

// ErrOffsetMismatch means a chunk was sent for an offset other than the
// upload's committed one.
var ErrOffsetMismatch = errors.New("chunk offset does not match upload offset")

// Upload is the committed state of a resumable chunked upload, which an
// interrupted client resumes from Offset. Meta holds the application's own
// fields as JSON.
type Upload struct {
	ID        string          `json:"id"`
	Owner     string          `json:"owner"`
	Size      int64           `json:"size"` // declared total bytes; 0 = unknown
	Offset    int64           `json:"offset"`
	Meta      json.RawMessage `json:"meta,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// LockUpload serializes work on one upload; callers hold it from
// GetUpload through AppendUpload, OpenUpload or DeleteUpload and pair it
// with defer unlock().
func (s *Local) LockUpload(id string) func() {
	return s.uploadLocks.lock(id)
}

// CreateUpload starts a resumable upload for owner. size is the declared
// total byte count (0 = unknown) and meta is stored as JSON.
func (s *Local) CreateUpload(owner string, size int64, meta any) (*Upload, error) {
	if size < 0 {
		return nil, errors.New("upload size must not be negative")
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	now := time.Now()
	u := &Upload{ID: hex.EncodeToString(id[:]), Owner: owner, Size: size, Meta: raw, CreatedAt: now}
	if err := s.saveUpload(u); err != nil {
		return nil, err
	}
	return u, nil
}

// GetUpload loads an upload owned by owner. Missing uploads, malformed IDs
// and other owners' uploads all report fs.ErrNotExist.
func (s *Local) GetUpload(owner, id string) (*Upload, error) {
	u, err := s.readUpload(id)
	if err != nil {
		return nil, err
	}
	if u.Owner != owner {
		return nil, fs.ErrNotExist
	}
	return u, nil
}

// AppendUpload writes src at the upload's committed offset, which offset
// must equal. The assembled bytes may not exceed maxBytes, nor the declared
// Size when there is one (ErrTooLarge). A failed append rolls the data back
// to the committed offset so a retry appends nothing stray.
func (s *Local) AppendUpload(u *Upload, offset int64, src io.Reader, maxBytes int64) error {
	if maxBytes <= 0 {
		return errors.New("a positive byte limit is required")
	}
	if offset != u.Offset {
		return ErrOffsetMismatch
	}
	limit := maxBytes - u.Offset
	if u.Size > 0 {
		limit = min(limit, u.Size-u.Offset)
	}
	if limit < 0 {
		return ErrTooLarge
	}
	dir, err := uploadKey(u.ID)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Join(dir, "data"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(u.Offset); err != nil {
		return err
	}
	if _, err := f.Seek(u.Offset, io.SeekStart); err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(src, limit+1))
	if err == nil && n > limit {
		err = ErrTooLarge
	}
	if err != nil {
		return errors.Join(err, f.Truncate(u.Offset))
	}
	if err := f.Close(); err != nil {
		return err
	}
	committed := *u
	committed.Offset += n
	if err := s.saveUpload(&committed); err != nil {
		return err
	}
	*u = committed
	return nil
}

// OpenUpload opens the assembled bytes for reading; the caller closes the
// file. Data that diverges from the committed offset is rejected.
func (s *Local) OpenUpload(u *Upload) (*os.File, error) {
	dir, err := uploadKey(u.ID)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Join(dir, "data"), os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.Size() != u.Offset {
		err = fmt.Errorf("upload data is %d bytes but its offset is %d", info.Size(), u.Offset)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// DeleteUpload removes an upload's state and data.
func (s *Local) DeleteUpload(u *Upload) error {
	dir, err := uploadKey(u.ID)
	if err != nil {
		return err
	}
	return s.RemoveAll(dir)
}

// GCUploads removes uploads not updated within maxAge and returns their
// keys; with dryRun it only reports them. It takes each upload's lock.
func (s *Local) GCUploads(maxAge time.Duration, dryRun bool) ([]string, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(UploadDir))
	root.Close()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-maxAge)
	var stale []string
	for _, e := range entries {
		if !e.IsDir() || !validUploadID(e.Name()) {
			continue
		}
		removed, err := s.gcUpload(e.Name(), cutoff, dryRun)
		if removed {
			stale = append(stale, filepath.Join(UploadDir, e.Name()))
		}
		if err != nil {
			return stale, err
		}
	}
	return stale, nil
}

func (s *Local) gcUpload(id string, cutoff time.Time, dryRun bool) (bool, error) {
	unlock := s.LockUpload(id)
	defer unlock()
	u, err := s.readUpload(id)
	if err != nil || u.UpdatedAt.After(cutoff) {
		// Unreadable state may be mid-creation; leave it for a later sweep.
		return false, nil
	}
	if dryRun {
		return true, nil
	}
	return true, s.DeleteUpload(u)
}

// IsUploadKey reports whether a storage key lies in UploadDir, so tree
// scans can skip in-flight uploads.
func IsUploadKey(key string) bool {
	key = filepath.Clean(key)
	return key == UploadDir || strings.HasPrefix(key, UploadDir+string(filepath.Separator))
}

func (s *Local) readUpload(id string) (*Upload, error) {
	dir, err := uploadKey(id)
	if err != nil {
		return nil, fs.ErrNotExist
	}
	f, err := s.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var u Upload
	if err := json.NewDecoder(f).Decode(&u); err != nil {
		return nil, err
	}
	if u.ID != id {
		return nil, fmt.Errorf("upload state names %q", u.ID)
	}
	return &u, nil
}

func (s *Local) saveUpload(u *Upload) error {
	dir, err := uploadKey(u.ID)
	if err != nil {
		return err
	}
	u.UpdatedAt = time.Now()
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return s.write(filepath.Join(dir, "state.json"), func(f *os.File) error {
		_, err := f.Write(data)
		return err
	}, nil)
}

func uploadKey(id string) (string, error) {
	if !validUploadID(id) {
		return "", errors.New("invalid upload id")
	}
	return filepath.Join(UploadDir, id), nil
}

func validUploadID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
