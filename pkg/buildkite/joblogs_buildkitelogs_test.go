package buildkite

import (
	"os"
	"testing"
	"time"

	buildkitelogs "github.com/buildkite/buildkite-logs"
	"github.com/buildkite/buildkite-logs/logparser"
	"github.com/stretchr/testify/require"
)

// newTestJobLog returns a JobLog holding the given lines in row order, read
// through the buildkite-logs adapter.
func newTestJobLog(t *testing.T, contents []string) JobLog {
	t.Helper()

	f, err := os.Create(t.TempDir() + "/job.parquet")
	require.NoError(t, err)
	defer f.Close()

	writer, err := buildkitelogs.NewParquetWriter(f)
	require.NoError(t, err)

	baseTime := time.Date(2025, 4, 22, 21, 43, 29, 0, time.UTC)
	entries := make([]*logparser.Entry, len(contents))
	for i, content := range contents {
		entries[i] = &logparser.Entry{
			Timestamp: baseTime.Add(time.Duration(i) * 100 * time.Millisecond),
			Content:   content,
			RawLine:   []byte(content),
		}
	}
	require.NoError(t, writer.WriteBatch(entries))
	require.NoError(t, writer.Close())

	return parquetJobLog{buildkitelogs.NewParquetReader(f.Name())}
}
