package buildkite

import (
	"bytes"
	"testing"

	"github.com/buildkite/buildkite-mcp-server/pkg/joblogs"
	"github.com/stretchr/testify/require"
)

// newTestJobLog returns a JobLog holding the given lines in row order, with
// timestamps 100ms apart.
func newTestJobLog(t *testing.T, contents []string) JobLog {
	t.Helper()

	const baseTime = 1745358209000 // 2025-04-22T21:43:29Z
	entries := func(yield func(joblogs.Entry, error) bool) {
		for i, content := range contents {
			if !yield(joblogs.Entry{Row: int64(i), Timestamp: baseTime + int64(i)*100, Content: content}, nil) {
				return
			}
		}
	}
	var buf bytes.Buffer
	_, err := joblogs.Write(&buf, entries, nil)
	require.NoError(t, err)
	reader, err := joblogs.Open(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)
	return testJobLog{Reader: reader}
}

type testJobLog struct {
	*joblogs.Reader
}

func (testJobLog) Close() error { return nil }
