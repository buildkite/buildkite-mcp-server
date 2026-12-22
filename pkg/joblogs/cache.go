package joblogs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/go-buildkite/v5"
	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/sync/singleflight"
)

var (
	// ErrJobLogUnavailable means the caller's credentials cannot read the
	// job's log. Buildkite returns not found to conceal access.
	ErrJobLogUnavailable = errors.New("job log does not exist or is not accessible")
	// ErrLogTooLarge means the log is longer than the configured maximum.
	ErrLogTooLarge = errors.New("log exceeds maximum allowed size")
)

// Metadata keys Cache stores in each file's footer.
const (
	jobStateKey = "joblogs.job_state"
	terminalKey = "joblogs.terminal"
	cachedAtKey = "joblogs.cached_at"
)

// API is the part of the Buildkite API the cache uses. Each call uses the
// credentials of the request in ctx.
type API interface {
	// JobLogExists checks access to the log and returns its size in bytes,
	// or -1 when the size is unknown.
	JobLogExists(ctx context.Context, org, pipeline, build, job string) (exists bool, size int64, err error)
	JobState(ctx context.Context, org, pipeline, build, job string) (string, error)
	DownloadJobLog(ctx context.Context, org, pipeline, build, job string, w io.Writer) error
}

// CacheOptions configures a Cache.
type CacheOptions struct {
	// MaxLogBytes rejects longer logs with ErrLogTooLarge; 0 means no limit.
	MaxLogBytes int64
	// MaxLineBytes truncates longer lines; 0 means DefaultMaxLineBytes.
	MaxLineBytes int
}

// Cache converts job logs to Parquet and keeps them in a Store.
type Cache struct {
	store   Store
	api     API
	options CacheOptions
	group   singleflight.Group
}

// segment is a valid key segment: Buildkite slugs, build numbers, and job
// UUIDs all fit, and none can name a parent directory.
var segment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func NewCache(store Store, api API, options CacheOptions) *Cache {
	if options.MaxLineBytes <= 0 {
		options.MaxLineBytes = DefaultMaxLineBytes
	}
	return &Cache{store: store, api: api, options: options}
}

// File is an open cached job log.
type File struct {
	*Reader
	object Object
}

func (f *File) Close() error { return f.object.Close() }

// rebuildTimeout bounds a shared rebuild so a stalled download or upload
// cannot wedge singleflight callers indefinitely.
const rebuildTimeout = 5 * time.Minute

// Open returns the job's log, rebuilding the cached copy when it is missing,
// when forceRefresh is set, or when the job was still running and the copy
// is older than ttl. It checks that the caller can read the log first, even
// when the log is cached.
func (c *Cache) Open(ctx context.Context, org, pipeline, build, job string, ttl time.Duration, forceRefresh bool) (_ *File, err error) {
	ctx, span := trace.Start(ctx, "joblogs.Open")
	defer span.End()

	key, err := c.key(org, pipeline, build, job)
	if err != nil {
		return nil, err
	}
	exists, size, err := c.api.JobLogExists(ctx, org, pipeline, build, job)
	if err != nil {
		return nil, fmt.Errorf("check job log access: %w", err)
	}
	if !exists {
		return nil, ErrJobLogUnavailable
	}

	if !forceRefresh {
		file, err := c.openFresh(ctx, key, org, pipeline, build, job, ttl)
		if file != nil || err != nil {
			span.SetAttributes(attribute.Bool("cache_hit", file != nil))
			return file, err
		}
	}
	span.SetAttributes(attribute.Bool("cache_hit", false))

	// Reject a log the HEAD reports as too large before downloading it. An
	// unknown size (-1) falls through to the streaming limit in rebuild.
	if c.options.MaxLogBytes > 0 && size > c.options.MaxLogBytes {
		return nil, fmt.Errorf("%w: %d bytes exceeds limit of %d bytes", ErrLogTooLarge, size, c.options.MaxLogBytes)
	}

	// Callers share one rebuild per key. It runs without the first caller's
	// cancellation (with a bounded timeout), so one caller giving up does not
	// fail the others.
	leader := false
	rebuild := c.group.DoChan(key, func() (any, error) {
		leader = true
		rebuildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rebuildTimeout)
		defer cancel()
		return nil, c.rebuild(rebuildCtx, key, org, pipeline, build, job)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-rebuild:
		if result.Err != nil {
			if !leader && isAuthError(result.Err) {
				// Another caller's credentials failed during the shared rebuild;
				// retry with this caller's own context instead of propagating
				// their 401/403.
				if err := c.rebuild(ctx, key, org, pipeline, build, job); err != nil {
					return nil, err
				}
			} else {
				return nil, result.Err
			}
		}
	}

	object, err := c.store.Open(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("open cached job log: %w", err)
	}
	reader, err := Open(object, object.Size())
	if err != nil {
		_ = object.Close()
		return nil, fmt.Errorf("open cached job log: %w", err)
	}
	return &File{Reader: reader, object: object}, nil
}

func (c *Cache) key(org, pipeline, build, job string) (string, error) {
	for _, part := range []string{org, pipeline, build, job} {
		if !segment.MatchString(part) {
			return "", fmt.Errorf("invalid job log identifier %q", part)
		}
	}
	return "v" + Version + "/" + org + "/" + pipeline + "/" + build + "/" + job + ".parquet", nil
}

// openFresh returns the cached log when it is still current, or nil.
func (c *Cache) openFresh(ctx context.Context, key, org, pipeline, build, job string, ttl time.Duration) (*File, error) {
	object, err := c.store.Open(ctx, key)
	if errors.Is(err, ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open cached job log: %w", err)
	}
	reader, err := Open(object, object.Size())
	if err != nil {
		// Written by another version or damaged: rebuild it.
		_ = object.Close()
		return nil, nil
	}
	file := &File{Reader: reader, object: object}

	if reader.Metadata(terminalKey) == "true" {
		return file, nil
	}
	cachedAt, err := time.Parse(time.RFC3339Nano, reader.Metadata(cachedAtKey))
	if err == nil && time.Since(cachedAt) <= ttl {
		// A job that finished since the copy was made has more log to fetch.
		state, err := c.api.JobState(ctx, org, pipeline, build, job)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("get job state: %w", err)
		}
		if !isTerminal(state) {
			return file, nil
		}
	}
	_ = file.Close()
	return nil, nil
}

func (c *Cache) rebuild(ctx context.Context, key, org, pipeline, build, job string) error {
	ctx, span := trace.Start(ctx, "joblogs.rebuild")
	defer span.End()

	// Read the state before the log, so a job that finishes during the
	// download is cached as running and fetched again later.
	state, err := c.api.JobState(ctx, org, pipeline, build, job)
	if err != nil {
		return fmt.Errorf("get job state: %w", err)
	}

	tmp, err := os.CreateTemp("", "bklog-*.parquet")
	if err != nil {
		return err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()

	raw, rawWriter := io.Pipe()
	limited := &limitWriter{w: rawWriter, limit: c.options.MaxLogBytes}
	downloadCtx, cancelDownload := context.WithCancel(ctx)
	defer cancelDownload()
	go func() {
		err := c.api.DownloadJobLog(downloadCtx, org, pipeline, build, job, limited)
		if err != nil && !errors.Is(err, ErrLogTooLarge) {
			err = fmt.Errorf("download job log: %w", err)
		}
		_ = rawWriter.CloseWithError(err)
	}()

	// Hide Close: the Parquet writer closes a sink that has one.
	rows, err := Write(struct{ io.Writer }{tmp}, Parse(raw, c.options.MaxLineBytes), map[string]string{
		jobStateKey: state,
		terminalKey: strconv.FormatBool(isTerminal(state)),
		cachedAtKey: time.Now().UTC().Format(time.RFC3339Nano),
	})
	// Abort and unblock the download if parsing stopped early.
	cancelDownload()
	_ = raw.CloseWithError(errors.New("parsing stopped"))
	if err != nil {
		return err
	}
	size, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	span.SetAttributes(
		attribute.Int64("log_bytes", limited.written),
		attribute.Int64("rows", rows),
		attribute.Int64("parquet_bytes", size),
		attribute.String("job_state", state),
	)

	if err := c.store.Put(ctx, key, io.NewSectionReader(tmp, 0, size)); err != nil {
		return fmt.Errorf("store job log: %w", err)
	}
	return nil
}

// limitWriter fails with ErrLogTooLarge once more than limit bytes are
// written. A limit of 0 means no limit.
type limitWriter struct {
	w       io.Writer
	limit   int64
	written int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.limit > 0 && l.written+int64(len(p)) > l.limit {
		return 0, fmt.Errorf("%w: more than %d bytes", ErrLogTooLarge, l.limit)
	}
	n, err := l.w.Write(p)
	l.written += int64(n)
	return n, err
}

// isAuthError reports whether err is a Buildkite 401 or 403 response tied to
// the caller's credentials.
func isAuthError(err error) bool {
	var errResp *buildkite.ErrorResponse
	return errors.As(err, &errResp) && errResp.Response != nil &&
		(errResp.Response.StatusCode == http.StatusUnauthorized || errResp.Response.StatusCode == http.StatusForbidden)
}

// isTerminal reports whether a job in this state can no longer change.
func isTerminal(state string) bool {
	switch state {
	case "finished", "passed", "failed", "canceled", "expired", "timed_out", "skipped", "broken":
		return true
	}
	return false
}

// BuildkiteAPI implements API with a go-buildkite client.
type BuildkiteAPI struct {
	Jobs *buildkite.JobsService
}

func (a BuildkiteAPI) JobLogExists(ctx context.Context, org, pipeline, build, job string) (bool, int64, error) {
	exists, resp, err := a.Jobs.JobLogExists(ctx, org, pipeline, build, job)
	if err != nil || !exists || resp == nil || resp.Response == nil {
		return exists, -1, err
	}
	// The API answers the HEAD with the log's size in Content-Length.
	return true, resp.ContentLength, nil
}

func (a BuildkiteAPI) JobState(ctx context.Context, org, pipeline, build, job string) (string, error) {
	j, _, err := a.Jobs.GetJob(ctx, org, pipeline, build, job)
	if err != nil {
		return "", err
	}
	return j.State, nil
}

func (a BuildkiteAPI) DownloadJobLog(ctx context.Context, org, pipeline, build, job string, w io.Writer) error {
	_, err := a.Jobs.DownloadJobLog(ctx, org, pipeline, build, job, w)
	return err
}
