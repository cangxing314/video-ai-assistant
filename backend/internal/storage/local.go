package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

var (
	ErrSizeMismatch   = errors.New("uploaded size does not match its declaration")
	ErrDigestMismatch = errors.New("uploaded SHA-256 does not match its declaration")
	ErrIncomplete     = errors.New("upload is incomplete")
)

type Local struct {
	root string
}

func NewLocal(root string) (*Local, error) {
	for _, folder := range []string{"staging", "sources", "frames"} {
		if err := os.MkdirAll(filepath.Join(root, folder), 0700); err != nil {
			return nil, err
		}
	}
	return &Local{root: root}, nil
}

func StagingKey(id string) string { return "staging/" + id }
func SourceKey(id string) string  { return "sources/" + id }

func (s *Local) Stage(ctx context.Context, key string, body io.Reader, size int64, digest []byte, finalize func(func() error) error) error {
	target, err := s.objectPath(key, "staging")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(target), ".upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := copyVerified(ctx, file, body, size, digest); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if finalize != nil {
		return finalize(func() error { return publish(file.Name(), target) })
	}
	return publish(file.Name(), target)
}

func (s *Local) Seal(ctx context.Context, stagingKey, sourceKey string, size int64, digest []byte, probe func(string) (int64, error)) (int64, error) {
	staged, err := s.objectPath(stagingKey, "staging")
	if err != nil {
		return 0, err
	}
	source, err := s.objectPath(sourceKey, "sources")
	if err != nil {
		return 0, err
	}
	file, err := os.Open(staged)
	if errors.Is(err, os.ErrNotExist) {
		return 0, ErrIncomplete
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if err := copyVerified(ctx, io.Discard, file, size, digest); err != nil {
		return 0, err
	}
	duration, err := probe(staged)
	if err != nil {
		return 0, err
	}
	// A staged upload is published once. Linking it gives the version a stable
	// name even after staging is collected and cannot overwrite an existing source.
	if err := publish(staged, source); err != nil {
		return 0, err
	}
	return duration, nil
}

func (s *Local) OpenSource(key string) (*os.File, error) {
	path, err := s.objectPath(key, "sources")
	if err != nil {
		return nil, err
	}
	return os.Open(path)
}

func (s *Local) StoreFrame(ctx context.Context, digest string, jpeg []byte) error {
	path, expected, err := s.framePath(digest)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".frame-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = copyVerified(ctx, file, bytes.NewReader(jpeg), int64(len(jpeg)), expected)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	return publish(file.Name(), path)
}

func (s *Local) OpenFrame(digest string) (*os.File, error) {
	path, _, err := s.framePath(digest)
	if err != nil {
		return nil, err
	}
	return os.Open(path)
}

func (s *Local) RemoveObject(key string) error {
	namespace, _, _ := strings.Cut(key, "/")
	if namespace != "sources" && namespace != "staging" {
		return errors.New("invalid object namespace")
	}
	path, err := s.objectPath(key, namespace)
	if err != nil {
		return err
	}
	return removeFile(path)
}

func (s *Local) RemoveFrame(digest string) error {
	path, _, err := s.framePath(digest)
	if err != nil {
		return err
	}
	return removeFile(path)
}

func removeFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("object is not a regular file")
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Local) framePath(digest string) (string, []byte, error) {
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size || hex.EncodeToString(decoded) != digest {
		return "", nil, errors.New("invalid frame digest")
	}
	return filepath.Join(s.root, "frames", digest), decoded, nil
}

func (s *Local) VerifySource(ctx context.Context, key string, size int64, digest []byte) error {
	file, err := s.OpenSource(key)
	if err != nil {
		return err
	}
	defer file.Close()
	return copyVerified(ctx, io.Discard, file, size, digest)
}

func (s *Local) objectPath(key, namespace string) (string, error) {
	id, ok := strings.CutPrefix(key, namespace+"/")
	parsed, err := uuid.Parse(id)
	if !ok || err != nil || parsed.String() != id {
		return "", errors.New("invalid object key")
	}
	return filepath.Join(s.root, namespace, id), nil
}

// linkFile is a seam for tests that need to simulate filesystems without hard links.
var linkFile = os.Link

// Publish exposes a completed file under its final name. Hard links are the
// preferred one-time publication because they preserve the staged copy; on
// filesystems or sandboxes that reject hard links, a verified copy preserves
// the same "publish once" contract without changing the source.
func Publish(from, to string) error {
	return publish(from, to)
}

// PublishExclusive keeps the same fallback but reports an existing target as
// os.ErrExist, for callers that must not silently reuse a previous output.
func PublishExclusive(from, to string) error {
	err := linkFile(from, to)
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return err
	}
	if _, statErr := os.Stat(to); statErr == nil {
		return os.ErrExist
	}
	return copyPublish(from, to)
}

func publish(from, to string) error {
	err := linkFile(from, to)
	if err == nil || errors.Is(err, os.ErrExist) {
		return nil
	}
	if _, statErr := os.Stat(to); statErr == nil {
		return nil
	}
	return copyPublish(from, to)
}

func copyPublish(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(to), ".publish-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, to); err != nil {
		if _, statErr := os.Stat(to); statErr == nil {
			return nil
		}
		return err
	}
	return nil
}

func copyVerified(ctx context.Context, dst io.Writer, src io.Reader, size int64, digest []byte) error {
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(contextReader{ctx, src}, size+1))
	if err != nil {
		return err
	}
	if n != size {
		return ErrSizeMismatch
	}
	if !bytes.Equal(hash.Sum(nil), digest) {
		return ErrDigestMismatch
	}
	return ctx.Err()
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
