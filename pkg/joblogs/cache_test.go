package joblogs

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gocloud.dev/blob/memblob"
)

type fakeAPI struct {
	mu        sync.Mutex
	log       string
	state     string
	denied    bool
	downloads atomic.Int32
	// release, when set, blocks downloads until it is closed.
	release chan struct{}
	err     error
}

func (f *fakeAPI) JobLogExists(context.Context, string, string, string, string) (bool, error) {
	return !f.denied, nil
}

func (f *fakeAPI) JobState(context.Context, string, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, nil
}

func (f *fakeAPI) DownloadJobLog(_ context.Context, _, _, _, _ string, w io.Writer) error {
	f.downloads.Add(1)
	if f.release != nil {
		<-f.release
	}
	if f.err != nil {
		return f.err
	}
	f.mu.Lock()
	log := f.log
	f.mu.Unlock()
	_, err := io.WriteString(w, log)
	return err
}

func (f *fakeAPI) set(state, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.log = state, log
}

func newTestCache(t *testing.T, store Store, api API, options CacheOptions) *Cache {
	t.Helper()
	c, err := NewCache(store, api, options)
	require.NoError(t, err)
	return c
}

func readContents(t *testing.T, c *Cache, ttl time.Duration, force bool) []string {
	t.Helper()
	file, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", ttl, force)
	require.NoError(t, err)
	defer file.Close()
	var out []string
	for entry, err := range file.Read(t.Context(), 0) {
		require.NoError(t, err)
		out = append(out, entry.Content)
	}
	return out
}

func TestCacheReusesFinishedJobLogs(t *testing.T) {
	api := &fakeAPI{state: "passed", log: "\x1b_bk;t=1\aone\ntwo\n"}
	c := newTestCache(t, DirStore(t.TempDir()), api, CacheOptions{})

	require.Equal(t, []string{"one", "two"}, readContents(t, c, time.Second, false))
	require.Equal(t, []string{"one", "two"}, readContents(t, c, 0, false))
	require.Equal(t, int32(1), api.downloads.Load())

	readContents(t, c, time.Hour, true)
	require.Equal(t, int32(2), api.downloads.Load(), "force refresh downloads again")
}

func TestCacheRefreshesRunningJobs(t *testing.T) {
	api := &fakeAPI{state: "running", log: "partial\n"}
	c := newTestCache(t, DirStore(t.TempDir()), api, CacheOptions{})

	require.Equal(t, []string{"partial"}, readContents(t, c, time.Hour, false))
	require.Equal(t, []string{"partial"}, readContents(t, c, time.Hour, false))
	require.Equal(t, int32(1), api.downloads.Load(), "a running job's copy is reused within the TTL")

	api.set("running", "partial\nmore\n")
	require.Equal(t, []string{"partial", "more"}, readContents(t, c, 0, false), "and rebuilt after it")

	api.set("failed", "partial\nmore\ndone\n")
	require.Equal(t, []string{"partial", "more", "done"}, readContents(t, c, time.Hour, false), "and rebuilt once the job finishes")
	readContents(t, c, 0, false)
	require.Equal(t, int32(3), api.downloads.Load(), "a finished job's copy never expires")
}

func TestCacheChecksAccessOnEveryOpen(t *testing.T) {
	api := &fakeAPI{state: "passed", log: "secret\n"}
	c := newTestCache(t, DirStore(t.TempDir()), api, CacheOptions{})
	readContents(t, c, time.Second, false)

	api.denied = true
	_, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", time.Second, false)
	require.ErrorIs(t, err, ErrJobLogUnavailable)
}

func TestCacheTenantsDoNotShareEntries(t *testing.T) {
	store := DirStore(t.TempDir())
	first := &fakeAPI{state: "passed", log: "tenant a\n"}
	second := &fakeAPI{state: "passed", log: "tenant b\n"}

	require.Equal(t, []string{"tenant a"}, readContents(t, newTestCache(t, store, first, CacheOptions{Tenant: "a"}), time.Second, false))
	require.Equal(t, []string{"tenant b"}, readContents(t, newTestCache(t, store, second, CacheOptions{Tenant: "b"}), time.Second, false))
	require.Equal(t, []string{"tenant a"}, readContents(t, newTestCache(t, store, first, CacheOptions{Tenant: "a"}), time.Second, false))
	require.Equal(t, int32(1), first.downloads.Load())

	_, err := NewCache(store, first, CacheOptions{Tenant: "../b"})
	require.Error(t, err)
}

func TestCacheRejectsUnsafeIdentifiers(t *testing.T) {
	c := newTestCache(t, DirStore(t.TempDir()), &fakeAPI{state: "passed"}, CacheOptions{})
	for _, id := range []string{"..", "a/b", "", ".hidden"} {
		_, err := c.Open(t.Context(), "org", id, "42", "job-1", time.Second, false)
		require.ErrorContains(t, err, "invalid job log identifier", id)
	}
}

func TestCacheLimitsLogSize(t *testing.T) {
	api := &fakeAPI{state: "passed", log: strings.Repeat("x", 100) + "\n"}
	c := newTestCache(t, DirStore(t.TempDir()), api, CacheOptions{MaxLogBytes: 50})
	_, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", time.Second, false)
	require.ErrorIs(t, err, ErrLogTooLarge)
}

func TestCachePassesDownloadErrorsThrough(t *testing.T) {
	denied := errors.New("401 unauthorized")
	c := newTestCache(t, DirStore(t.TempDir()), &fakeAPI{state: "passed", err: denied}, CacheOptions{})
	_, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", time.Second, false)
	require.ErrorIs(t, err, denied)
}

func TestCacheRebuildsOncePerKey(t *testing.T) {
	api := &fakeAPI{state: "passed", log: "shared\n", release: make(chan struct{})}
	c := newTestCache(t, DirStore(t.TempDir()), api, CacheOptions{})

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { readContents(t, c, time.Second, false) })
	}
	require.Eventually(t, func() bool { return api.downloads.Load() == 1 }, time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond) // let the other callers join the rebuild
	close(api.release)
	wg.Wait()
	require.Equal(t, int32(1), api.downloads.Load())
}

func TestBlobStore(t *testing.T) {
	store := &BlobStore{Bucket: memblob.OpenBucket(nil)}
	api := &fakeAPI{state: "passed", log: "from the bucket\n"}
	c := newTestCache(t, store, api, CacheOptions{Tenant: "acme"})

	require.Equal(t, []string{"from the bucket"}, readContents(t, c, time.Second, false))
	require.Equal(t, []string{"from the bucket"}, readContents(t, c, time.Second, false))
	require.Equal(t, int32(1), api.downloads.Load())

	exists, err := store.Bucket.Exists(t.Context(), "v1/acme/org/pipeline/42/job-1.parquet")
	require.NoError(t, err)
	require.True(t, exists)

	_, err = store.Open(t.Context(), "missing")
	require.ErrorIs(t, err, ErrNotExist)
}
