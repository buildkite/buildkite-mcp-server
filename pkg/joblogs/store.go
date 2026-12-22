package joblogs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gocloud.dev/blob"
	_ "gocloud.dev/blob/s3blob" // s3:// cache URLs
	"gocloud.dev/gcerrors"
)

// ErrNotExist means the store holds no object under the key.
var ErrNotExist = errors.New("job log is not cached")

// Store holds cached job logs.
type Store interface {
	// Open returns ErrNotExist when the key is absent.
	Open(ctx context.Context, key string) (Object, error)
	// Put stores r under key, replacing any existing object. Readers see
	// either the old object or the new one, never a partial write.
	Put(ctx context.Context, key string, r io.Reader) error
}

// Object is a stored job log.
type Object interface {
	io.ReaderAt
	Size() int64
	Close() error
}

// OpenStore opens the store for a cache URL. An empty URL or a file:// URL
// selects a local directory; other URLs, such as s3://bucket?region=us-east-1,
// select a blob store. The empty URL uses ~/.bklog, or $TMPDIR/bklog in a
// container or CI job, as earlier releases did.
func OpenStore(ctx context.Context, cacheURL string) (Store, io.Closer, error) {
	if cacheURL == "" {
		dir, err := defaultCacheDir()
		if err != nil {
			return nil, nil, err
		}
		return DirStore(dir), io.NopCloser(nil), nil
	}

	u, err := url.Parse(cacheURL)
	if err != nil {
		return nil, nil, fmt.Errorf("parse cache URL: %w", err)
	}
	if u.Scheme == "file" {
		dir, err := fileURLDir(u)
		if err != nil {
			return nil, nil, err
		}
		return DirStore(dir), io.NopCloser(nil), nil
	}

	bucket, err := blob.OpenBucket(ctx, cacheURL)
	if err != nil {
		return nil, nil, fmt.Errorf("open cache bucket: %w", err)
	}
	return &BlobStore{Bucket: bucket}, bucket, nil
}

func fileURLDir(u *url.URL) (string, error) {
	return fileURLDirWithSeparator(u, os.PathSeparator)
}

func fileURLDirWithSeparator(u *url.URL, sep rune) (string, error) {
	dir := u.Path
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		dir = u.Host + u.Path
	} else if sep != '/' {
		dir = strings.TrimPrefix(dir, "/")
	}
	if dir == "" {
		return "", fmt.Errorf("parse cache URL %q: missing directory path", u.String())
	}
	if sep != '/' {
		return strings.ReplaceAll(dir, "/", string(sep)), nil
	}
	return filepath.FromSlash(dir), nil
}

func defaultCacheDir() (string, error) {
	dir := filepath.Join(os.TempDir(), "bklog")
	if home, err := os.UserHomeDir(); err == nil && !inContainerOrCI() {
		dir = filepath.Join(home, ".bklog")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create cache directory: %w", err)
	}
	return dir, nil
}

func inContainerOrCI() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	for _, name := range []string{"KUBERNETES_SERVICE_HOST", "CI", "CONTINUOUS_INTEGRATION", "BUILDKITE", "GITHUB_ACTIONS", "GITLAB_CI", "JENKINS_URL", "TEAMCITY_VERSION"} {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}

// DirStore stores each object as a file under a local directory.
type DirStore string

func (d DirStore) path(key string) string {
	return filepath.Join(string(d), filepath.FromSlash(key))
}

func (d DirStore) Open(_ context.Context, key string) (Object, error) {
	f, err := os.Open(d.path(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return newFileObject(f, false)
}

func (d DirStore) Put(_ context.Context, key string, r io.Reader) (err error) {
	path := d.path(key)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Write next to the target so the rename is atomic.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// BlobStore stores objects in a gocloud.dev bucket, such as S3.
type BlobStore struct {
	Bucket *blob.Bucket
}

// Open downloads the object to a temporary file, which Close removes.
func (b *BlobStore) Open(ctx context.Context, key string) (Object, error) {
	r, err := b.Bucket.NewReader(ctx, key, nil)
	if gcerrors.Code(err) == gcerrors.NotFound {
		return nil, ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	defer r.Close()

	tmp, err := os.CreateTemp("", "bklog-*.parquet")
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, fmt.Errorf("download cached job log: %w", err)
	}
	return newFileObject(tmp, true)
}

func (b *BlobStore) Put(ctx context.Context, key string, r io.Reader) error {
	// Cancelling the context before Close aborts the upload, so no partial object is stored.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w, err := b.Bucket.NewWriter(ctx, key, nil)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		cancel()
		_ = w.Close()
		return err
	}
	return w.Close()
}

type fileObject struct {
	*os.File
	size   int64
	remove bool
}

func newFileObject(f *os.File, remove bool) (Object, error) {
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &fileObject{File: f, size: info.Size(), remove: remove}, nil
}

func (f *fileObject) Size() int64 { return f.size }

func (f *fileObject) Close() error {
	err := f.File.Close()
	if f.remove {
		err = errors.Join(err, os.Remove(f.Name()))
	}
	return err
}
