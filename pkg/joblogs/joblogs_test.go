package joblogs

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
	"github.com/stretchr/testify/require"
)

func parseAll(t *testing.T, raw string, maxLineBytes int) []Entry {
	t.Helper()
	var entries []Entry
	for entry, err := range Parse(strings.NewReader(raw), maxLineBytes) {
		require.NoError(t, err)
		entries = append(entries, entry)
	}
	return entries
}

// openLines writes one entry per line, with row-based timestamps, and opens the result.
func openLines(t *testing.T, lines []string) *Reader {
	t.Helper()
	var raw strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&raw, "\x1b_bk;t=%d\a%s\n", 1000+i, line)
	}
	var buf bytes.Buffer
	_, err := Write(&buf, Parse(strings.NewReader(raw.String()), DefaultMaxLineBytes), nil)
	require.NoError(t, err)
	r, err := Open(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)
	return r
}

type found struct {
	Row           int64
	Before, After []int64
}

func search(t *testing.T, r *Reader, opts SearchOptions) []found {
	t.Helper()
	rows := func(entries []Entry) []int64 {
		var out []int64
		for _, e := range entries {
			out = append(out, e.Row)
		}
		return out
	}
	var out []found
	for m, err := range r.Search(t.Context(), opts) {
		require.NoError(t, err)
		out = append(out, found{m.Match.Row, rows(m.BeforeContext), rows(m.AfterContext)})
	}
	return out
}

func TestParse(t *testing.T) {
	raw := "\x1b_bk;t=1700000000123\a\x1b[31mERROR\x1b[0m: boom  \r\n" +
		"no timestamp\n" +
		"\x1b_bk;t=17\aprogress 1\x1b_bk;t=18\aprogress 2\n" +
		"\x1b_bk;t=bad\atext\n" +
		"last line without newline"

	require.Equal(t, []Entry{
		{Row: 0, Timestamp: 1700000000123, Content: "ERROR: boom"},
		{Row: 1, Content: "no timestamp"},
		{Row: 2, Timestamp: 17, Content: "progress 1"},
		{Row: 3, Content: "text"},
		{Row: 4, Content: "last line without newline"},
	}, parseAll(t, raw, DefaultMaxLineBytes))
}

func TestParseTruncatesLongLines(t *testing.T) {
	entries := parseAll(t, strings.Repeat("a", 100)+"\n"+strings.Repeat("b", 40)+"\r\nnext\n", 40)
	require.Equal(t, strings.Repeat("a", 25)+"... [truncated]", entries[0].Content)
	require.Equal(t, strings.Repeat("b", 40), entries[1].Content, "a line of exactly the limit is kept")
	require.Equal(t, "next", entries[2].Content)

	// Truncating inside a multi-byte UTF-8 rune backs up to a rune boundary.
	utf8Line := strings.Repeat("é", 25) + "\n" // 50 bytes > 40; cut at 25 lands mid-rune
	got := parseAll(t, utf8Line, 40)
	require.Len(t, got, 1)
	require.Equal(t, strings.Repeat("é", 12)+truncationSuffix, got[0].Content)
	require.True(t, utf8.ValidString(got[0].Content))

	// A limit smaller than the suffix still bounds the line length.
	tiny := parseAll(t, strings.Repeat("x", 20)+"\n", 8)
	require.LessOrEqual(t, len(tiny[0].Content), 8)

	// Non-positive limits fall back to DefaultMaxLineBytes without panicking.
	require.Equal(t, []Entry{{Row: 0, Content: "hello"}}, parseAll(t, "hello\n", 0))
	require.Equal(t, []Entry{{Row: 0, Content: "hello"}}, parseAll(t, "hello\n", -5))
}

func TestWriteAndReadAcrossRowGroups(t *testing.T) {
	lines := make([]string, rowGroupRows*2+5)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i)
	}
	r := openLines(t, lines)
	require.Equal(t, int64(len(lines)), r.RowCount())

	var got []Entry
	for entry, err := range r.Read(t.Context(), rowGroupRows-2) {
		require.NoError(t, err)
		got = append(got, entry)
		if len(got) == 4 {
			break
		}
	}
	require.Equal(t, []Entry{
		{Row: rowGroupRows - 2, Timestamp: 1000 + rowGroupRows - 2, Content: fmt.Sprintf("line %d", rowGroupRows-2)},
		{Row: rowGroupRows - 1, Timestamp: 1000 + rowGroupRows - 1, Content: fmt.Sprintf("line %d", rowGroupRows-1)},
		{Row: rowGroupRows, Timestamp: 1000 + rowGroupRows, Content: fmt.Sprintf("line %d", rowGroupRows)},
		{Row: rowGroupRows + 1, Timestamp: 1000 + rowGroupRows + 1, Content: fmt.Sprintf("line %d", rowGroupRows+1)},
	}, got)

	for entry, err := range r.Read(t.Context(), r.RowCount()) {
		t.Fatalf("reading from the end must yield nothing, got %v, %v", entry, err)
	}
}

func TestOpenRejectsOtherVersions(t *testing.T) {
	writeRaw := func(version string) []byte {
		var buf bytes.Buffer
		w, err := pqarrow.NewFileWriter(schema, &buf, parquet.NewWriterProperties(), pqarrow.DefaultWriterProps())
		require.NoError(t, err)
		if version != "" {
			require.NoError(t, w.AppendKeyValueMetadata(VersionKey, version))
		}
		require.NoError(t, w.Close())
		return buf.Bytes()
	}

	for _, version := range []string{"", "0", "99"} {
		data := writeRaw(version)
		_, err := Open(bytes.NewReader(data), int64(len(data)))
		require.ErrorIs(t, err, ErrUnsupportedVersion, "version=%q", version)
	}

	_, err := Open(bytes.NewReader([]byte("not parquet")), 11)
	require.Error(t, err)
}

func TestEmptyLog(t *testing.T) {
	r := openLines(t, nil)
	require.Equal(t, int64(0), r.RowCount())
	require.Empty(t, search(t, r, SearchOptions{Pattern: ""}))
	require.Empty(t, search(t, r, SearchOptions{Pattern: "", Reverse: true}))
}

func TestSearchKeepsMatchesInsideContext(t *testing.T) {
	r := openLines(t, []string{"line 0", "fail A", "fail B", "line 3", "line 4", "line 5"})
	require.Equal(t, []found{
		{Row: 1, Before: []int64{0}, After: []int64{2, 3}},
		{Row: 2, Before: []int64{0, 1}, After: []int64{3, 4}},
	}, search(t, r, SearchOptions{Pattern: "fail", BeforeContext: 2, AfterContext: 2}))
}

func TestSearchMatchesTextWithoutANSI(t *testing.T) {
	r := openLines(t, []string{"\x1b[90m# BUILDKITE_STACK_NAME added\x1b[0m", "plain"})
	require.Equal(t, []found{{Row: 0}}, search(t, r, SearchOptions{Pattern: "^# BUILDKITE_STACK_NAME added$"}))
}

func TestReverseSearchKeepsContextInFileOrder(t *testing.T) {
	r := openLines(t, []string{"a", "~~~ one", "b", "c", "~~~ two", "d", "e"})
	require.Equal(t, []found{
		{Row: 4, Before: []int64{2, 3}, After: []int64{5}},
		{Row: 1, Before: []int64{0}, After: []int64{2}},
	}, search(t, r, SearchOptions{Pattern: "^~~~ ", Reverse: true, BeforeContext: 2, AfterContext: 1}))

	require.Equal(t, []found{{Row: 1}}, search(t, r, SearchOptions{Pattern: "^~~~ ", Reverse: true, SeekStart: 3}))
	require.Equal(t, []found{{Row: 4}}, search(t, r, SearchOptions{Pattern: "^~~~ ", SeekStart: 2}))
}

func TestSearchAcrossRowGroups(t *testing.T) {
	lines := make([]string, rowGroupRows+10)
	for i := range lines {
		lines[i] = "filler"
	}
	lines[rowGroupRows-1] = "ERROR at end of group"
	lines[rowGroupRows+9] = "error at end of log"
	r := openLines(t, lines)

	require.Equal(t, []found{
		{Row: rowGroupRows - 1, Before: []int64{rowGroupRows - 2}, After: []int64{rowGroupRows}},
		{Row: rowGroupRows + 9, Before: []int64{rowGroupRows + 8}},
	}, search(t, r, SearchOptions{Pattern: "error|failed", BeforeContext: 1, AfterContext: 1}))

	reverse := search(t, r, SearchOptions{Pattern: "error|failed", Reverse: true})
	require.Equal(t, []int64{rowGroupRows + 9, rowGroupRows - 1}, []int64{reverse[0].Row, reverse[1].Row})
}

func TestSearchCaseFolding(t *testing.T) {
	// The Kelvin sign (U+212A) and long s (U+017F) fold to k and s in Go's
	// (?i), but not when bytes are lower-cased.
	r := openLines(t, []string{"Killed", "\u212aILLED", "Pa\u017f\u017fed", "nothing"})
	got := func(opts SearchOptions) []int64 {
		var rows []int64
		for _, f := range search(t, r, opts) {
			rows = append(rows, f.Row)
		}
		return rows
	}
	require.Equal(t, []int64{0, 1}, got(SearchOptions{Pattern: "killed"}))
	require.Equal(t, []int64{2}, got(SearchOptions{Pattern: "PASSED"}))
	require.Equal(t, []int64{0}, got(SearchOptions{Pattern: "Killed", CaseSensitive: true}))
	require.Empty(t, got(SearchOptions{Pattern: "killed", CaseSensitive: true}))
	require.Equal(t, []int64{2, 3}, got(SearchOptions{Pattern: "kill", InvertMatch: true}))

	// Go's regexp decodes invalid UTF-8 bytes as utf8.RuneError; the prefilter
	// must not drop those lines by looking for the 3-byte encoding of U+FFFD.
	invalidUTF8 := openLines(t, []string{"ok", "bad \xff byte", "fine"})
	require.Equal(t, []found{{Row: 1}}, search(t, invalidUTF8, SearchOptions{Pattern: "bad \ufffd", CaseSensitive: true}))
}

func TestRequiredLiterals(t *testing.T) {
	tests := []struct {
		pattern string
		want    []string
	}{
		{"(?i)error|failed", []string{"error", "failed"}},
		{`\bpanic: .*`, []string{"panic: "}},
		{"(timeout|deadline) exceeded", []string{" exceeded"}},
		{"fail(ed|ure)?", []string{"fail"}},
		{"(?i)k", []string{"k"}},
		{".*", nil},
		{"a|.*", nil},
		{"(?i)ошибка", nil},
		{"bad \ufffd", nil},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			p := newPrefilter(tt.pattern)
			if tt.want == nil {
				require.Nil(t, p)
				return
			}
			require.NotNil(t, p)
			var got []string
			for _, lit := range p.literals {
				got = append(got, string(lit))
			}
			require.Equal(t, tt.want, got)
		})
	}
}
