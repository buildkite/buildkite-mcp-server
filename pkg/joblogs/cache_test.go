package joblogs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buildkite/go-buildkite/v5"
	"github.com/stretchr/testify/require"
	"gocloud.dev/blob/memblob"
)

type fakeAPI struct {
	mu          sync.Mutex
	log         string
	state       string
	denied      bool
	unknownSize bool
	downloads   atomic.Int32
	// release, when set, blocks downloads until it is closed.
	release chan struct{}
	err     error
}

func (f *fakeAPI) JobLogExists(context.Context, string, string, string, string) (bool, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.denied || f.unknownSize {
		return !f.denied, -1, nil
	}
	return true, int64(len(f.log)), nil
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
	c := NewCache(DirStore(t.TempDir()), api, CacheOptions{})

	require.Equal(t, []string{"one", "two"}, readContents(t, c, time.Second, false))
	require.Equal(t, []string{"one", "two"}, readContents(t, c, 0, false))
	require.Equal(t, int32(1), api.downloads.Load())

	readContents(t, c, time.Hour, true)
	require.Equal(t, int32(2), api.downloads.Load(), "force refresh downloads again")
}

func TestCacheRefreshesRunningJobs(t *testing.T) {
	api := &fakeAPI{state: "running", log: "partial\n"}
	c := NewCache(DirStore(t.TempDir()), api, CacheOptions{})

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
	c := NewCache(DirStore(t.TempDir()), api, CacheOptions{})
	readContents(t, c, time.Second, false)

	api.denied = true
	_, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", time.Second, false)
	require.ErrorIs(t, err, ErrJobLogUnavailable)
}

func TestCacheRejectsUnsafeIdentifiers(t *testing.T) {
	c := NewCache(DirStore(t.TempDir()), &fakeAPI{state: "passed"}, CacheOptions{})
	for _, id := range []string{"..", "a/b", "", ".hidden"} {
		_, err := c.Open(t.Context(), "org", id, "42", "job-1", time.Second, false)
		require.ErrorContains(t, err, "invalid job log identifier", id)
	}
}

func TestCacheLimitsLogSize(t *testing.T) {
	t.Run("from HEAD Content-Length", func(t *testing.T) {
		api := &fakeAPI{state: "passed", log: strings.Repeat("x", 100) + "\n"}
		c := NewCache(DirStore(t.TempDir()), api, CacheOptions{MaxLogBytes: 50})
		_, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", time.Second, false)
		require.ErrorIs(t, err, ErrLogTooLarge)
		require.Zero(t, api.downloads.Load(), "a log reported as too large should not be downloaded")
	})

	t.Run("while streaming when size is unknown", func(t *testing.T) {
		api := &fakeAPI{state: "passed", log: strings.Repeat("x", 100) + "\n", unknownSize: true}
		c := NewCache(DirStore(t.TempDir()), api, CacheOptions{MaxLogBytes: 50})
		_, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", time.Second, false)
		require.ErrorIs(t, err, ErrLogTooLarge)
		require.Equal(t, int32(1), api.downloads.Load())
	})
}

func TestBuildkiteAPIJobLogExistsSize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/v2/organizations/org/pipelines/pipe/builds/1/jobs/sized/log":
			w.Header().Set("Content-Length", "12345")
			w.WriteHeader(http.StatusOK)
		case "/v2/organizations/org/pipelines/pipe/builds/1/jobs/unsized/log":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := buildkite.NewOpts(
		buildkite.WithBaseURL(srv.URL),
		buildkite.WithHTTPClient(srv.Client()),
	)
	require.NoError(t, err)
	api := BuildkiteAPI{Jobs: client.Jobs}

	exists, size, err := api.JobLogExists(t.Context(), "org", "pipe", "1", "sized")
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, int64(12345), size)

	exists, size, err = api.JobLogExists(t.Context(), "org", "pipe", "1", "unsized")
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, int64(-1), size)

	exists, size, err = api.JobLogExists(t.Context(), "org", "pipe", "1", "missing")
	require.NoError(t, err)
	require.False(t, exists)
	require.Equal(t, int64(-1), size)
}

func TestCachePassesDownloadErrorsThrough(t *testing.T) {
	denied := errors.New("401 unauthorized")
	c := NewCache(DirStore(t.TempDir()), &fakeAPI{state: "passed", err: denied}, CacheOptions{})
	_, err := c.Open(t.Context(), "org", "pipeline", "42", "job-1", time.Second, false)
	require.ErrorIs(t, err, denied)
}

func TestCacheRebuildsOncePerKey(t *testing.T) {
	api := &fakeAPI{state: "passed", log: "shared\n", release: make(chan struct{})}
	c := NewCache(DirStore(t.TempDir()), api, CacheOptions{})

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
	c := NewCache(store, api, CacheOptions{})

	require.Equal(t, []string{"from the bucket"}, readContents(t, c, time.Second, false))
	require.Equal(t, []string{"from the bucket"}, readContents(t, c, time.Second, false))
	require.Equal(t, int32(1), api.downloads.Load())

	exists, err := store.Bucket.Exists(t.Context(), "v"+Version+"/org/pipeline/42/job-1.parquet")
	require.NoError(t, err)
	require.True(t, exists)

	_, err = store.Open(t.Context(), "missing")
	require.ErrorIs(t, err, ErrNotExist)
}

func TestCacheRebuildsDamagedEntry(t *testing.T) {
	store := DirStore(t.TempDir())
	require.NoError(t, store.Put(t.Context(), "v"+Version+"/org/pipeline/42/job-1.parquet", strings.NewReader("not parquet")))

	api := &fakeAPI{state: "passed", log: "rebuilt\n"}
	c := NewCache(store, api, CacheOptions{})
	require.Equal(t, []string{"rebuilt"}, readContents(t, c, time.Second, false))
	require.Equal(t, int32(1), api.downloads.Load())
}

type tokenCtxKey struct{}

type tokenScopedAPI struct {
	mu      sync.Mutex
	started chan struct{}
	release chan struct{}
}

func (a *tokenScopedAPI) JobLogExists(context.Context, string, string, string, string) (bool, int64, error) {
	return true, -1, nil
}

func (a *tokenScopedAPI) JobState(ctx context.Context, _, _, _, _ string) (string, error) {
	if ctx.Value(tokenCtxKey{}) == "bad" {
		a.mu.Lock()
		select {
		case <-a.started:
		default:
			close(a.started)
		}
		a.mu.Unlock()
		<-a.release
		return "", &buildkite.ErrorResponse{
			Response: &http.Response{StatusCode: http.StatusUnauthorized},
			Message:  "unauthorized",
		}
	}
	return "passed", nil
}

func (a *tokenScopedAPI) DownloadJobLog(_ context.Context, _, _, _, _ string, w io.Writer) error {
	_, err := io.WriteString(w, "ok\n")
	return err
}

func TestCacheDoesNotFanOutCallerAuthError(t *testing.T) {
	api := &tokenScopedAPI{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	c := NewCache(DirStore(t.TempDir()), api, CacheOptions{})

	badCtx := context.WithValue(t.Context(), tokenCtxKey{}, "bad")
	goodCtx := context.WithValue(t.Context(), tokenCtxKey{}, "good")

	badErrCh := make(chan error, 1)
	go func() {
		_, err := c.Open(badCtx, "org", "pipeline", "42", "job-1", time.Second, false)
		badErrCh <- err
	}()
	<-api.started

	goodResCh := make(chan error, 1)
	go func() {
		f, err := c.Open(goodCtx, "org", "pipeline", "42", "job-1", time.Second, false)
		if err == nil {
			_ = f.Close()
		}
		goodResCh <- err
	}()
	time.Sleep(20 * time.Millisecond) // let good caller join the shared flight
	close(api.release)

	badErr := <-badErrCh
	var errResp *buildkite.ErrorResponse
	require.ErrorAs(t, badErr, &errResp)
	require.Equal(t, http.StatusUnauthorized, errResp.Response.StatusCode)

	require.NoError(t, <-goodResCh)
}

func TestOpenStoreFileURLs(t *testing.T) {
	tests := []struct {
		raw     string
		want    DirStore
		wantErr bool
	}{
		{raw: "file://./bklog", want: DirStore(filepath.FromSlash("./bklog"))},
		{raw: "file://", wantErr: true},
		{raw: "file://localhost", wantErr: true},
	}
	if os.PathSeparator == '\\' {
		tests = append(tests,
			struct {
				raw     string
				want    DirStore
				wantErr bool
			}{raw: "file:///C:/bklog", want: DirStore(`C:\bklog`)},
			struct {
				raw     string
				want    DirStore
				wantErr bool
			}{raw: "file://localhost/C:/bklog", want: DirStore(`C:\bklog`)},
		)
	} else {
		tests = append(tests,
			struct {
				raw     string
				want    DirStore
				wantErr bool
			}{raw: "file:///tmp/bklog", want: DirStore("/tmp/bklog")},
			struct {
				raw     string
				want    DirStore
				wantErr bool
			}{raw: "file://localhost/tmp/bklog", want: DirStore("/tmp/bklog")},
		)
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			store, closer, err := OpenStore(t.Context(), tt.raw)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			defer closer.Close()
			require.Equal(t, tt.want, store)
		})
	}

	// Verify both Unix and Windows file:// path normalization on every OS.
	sepTests := []struct {
		name    string
		sep     rune
		raw     string
		want    string
		wantErr bool
	}{
		{name: "unix/abs", sep: '/', raw: "file:///tmp/bklog", want: "/tmp/bklog"},
		{name: "unix/localhost", sep: '/', raw: "file://localhost/tmp/bklog", want: "/tmp/bklog"},
		{name: "unix/rel", sep: '/', raw: "file://./bklog", want: "./bklog"},
		{name: "windows/drive", sep: '\\', raw: "file:///C:/bklog", want: `C:\bklog`},
		{name: "windows/localhost-drive", sep: '\\', raw: "file://localhost/C:/bklog", want: `C:\bklog`},
		{name: "windows/rel", sep: '\\', raw: "file://./bklog", want: `.\bklog`},
		{name: "windows/root-only", sep: '\\', raw: "file:///", wantErr: true},
	}
	for _, tt := range sepTests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse(tt.raw)
			require.NoError(t, err)
			got, err := fileURLDirWithSeparator(u, tt.sep)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}
