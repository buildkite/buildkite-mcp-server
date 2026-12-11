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
		// Output written in chunks has a timestamp before each chunk.
		"\x1b_bk;t=17\aprogress 1\x1b_bk;t=18\a, 2\n" +
		"\x1b_bk;t=bad\atext\n" +
		"last line without newline"

	require.Equal(t, []Entry{
		{Row: 0, Timestamp: 1700000000123, Content: "ERROR: boom"},
		{Row: 1, Content: "no timestamp"},
		{Row: 2, Timestamp: 17, Content: "progress 1, 2"},
		{Row: 3, Content: "text"},
		{Row: 4, Content: "last line without newline"},
	}, parseAll(t, raw, DefaultMaxLineBytes))
}

func TestParseProgramStatus(t *testing.T) {
	raw := "\x1b_bk;t=1\abefore any hook\n" +
		// A hook header opens a record; reports end with ST or BEL.
		"\x1b_bk;t=2\a~~~ Running hook a" + report("state=working:id=hook/a:app=agent:msg=UnVubmluZw==") + "\n" +
		"\x1b_bk;t=3\aoutput of a\n" +
		// A line with only reports joins the next line with text.
		"\x1b_bk;t=4\a" + report("state=working:id=hook/a/step") + "\n" +
		"\x1b_bk;t=5\astep output\n" +
		// A report in a later chunk of the line is kept.
		"\x1b_bk;t=6\astep \x1b_bk;t=7\adone" + report("state=done:id=hook/a/step") + "\n" +
		"\x1b_bk;t=8\aback in a\n" +
		// Malformed reports are removed and dropped: unknown state, bad id,
		// msg that does not decode, and a control character in msg.
		"\x1b_bk;t=9\aignored" + report("state=bogus:id=hook/a") + report("state=done:id=a//b") +
		report("state=done:id=hook/a:msg=A") + report("state=done:id=hook/a:msg=AQ==") + "\n" +
		"\x1b_bk;t=10\a~~~ Running hook b" + report("state=done:id=hook/a") + "\x1b]7501;state=blocked:kind=auth:progress=40:id=hook/b\a\n" +
		"\x1b_bk;t=11\aoutput of b\n" +
		// Reports on the last line join the previous entry.
		"\x1b_bk;t=12\a" + report("state=clear") + "\n"

	working := Report{ID: "hook/a", State: "working", App: "agent", Msg: "Running", Progress: -1, Timestamp: 2}
	step := Report{ID: "hook/a/step", State: "working", Progress: -1, Timestamp: 4}
	stepDone := Report{ID: "hook/a/step", State: "done", Progress: -1, Timestamp: 7}
	done := Report{ID: "hook/a", State: "done", Progress: -1, Timestamp: 10}
	blocked := Report{ID: "hook/b", State: "blocked", Kind: "auth", Progress: 40, Timestamp: 10}
	clear := Report{State: "clear", Progress: -1, Timestamp: 12}
	require.Equal(t, []Entry{
		{Row: 0, Timestamp: 1, Content: "before any hook"},
		{Row: 1, Timestamp: 2, Content: "~~~ Running hook a", Section: "hook/a", Reports: []Report{working}},
		{Row: 2, Timestamp: 3, Content: "output of a", Section: "hook/a"},
		{Row: 3, Timestamp: 5, Content: "step output", Section: "hook/a/step", Reports: []Report{step}},
		{Row: 4, Timestamp: 6, Content: "step done", Section: "hook/a", Reports: []Report{stepDone}},
		{Row: 5, Timestamp: 8, Content: "back in a", Section: "hook/a"},
		{Row: 6, Timestamp: 9, Content: "ignored", Section: "hook/a"},
		{Row: 7, Timestamp: 10, Content: "~~~ Running hook b", Section: "hook/b", Reports: []Report{done, blocked}},
		{Row: 8, Timestamp: 11, Content: "output of b", Section: "hook/b", Reports: []Report{clear}},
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

	for range r.Read(t.Context(), r.RowCount()) {
		t.Fatal("reading from the end yields nothing")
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

func report(body string) string { return "\x1b]7501;" + body + "\x1b\\" }

// openSectionLog returns a log with nested records, a sibling whose id
// extends another's, and a final clear. Row i has timestamp 1000+i.
func openSectionLog(t *testing.T) *Reader {
	t.Helper()
	return openLines(t, []string{
		"setup",
		"~~~ a" + report("state=working:id=hook/a:app=agent"),
		"error in a",
		"~~~ a step" + report("state=working:id=hook/a/step"),
		"error in step",
		"after step" + report("state=done:id=hook/a/step"),
		"~~~ ab" + report("state=done:id=hook/a") + report("state=blocked:id=hook/ab:kind=auth:progress=40:msg=V2FpdGluZw=="),
		"error in ab",
		"teardown" + report("state=clear"),
	})
}

func TestSections(t *testing.T) {
	sections, err := openSectionLog(t).Sections(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Section{
		{ID: "hook/a", State: "done", Progress: -1, StartTime: 1001, EndTime: 1006, FirstRow: 1, LastRow: 5, Rows: 5},
		{ID: "hook/a/step", State: "done", Progress: -1, StartTime: 1003, EndTime: 1005, FirstRow: 3, LastRow: 4, Rows: 2},
		// Cleared while blocked: it keeps its last state and ends at the clear.
		{ID: "hook/ab", State: "blocked", Kind: "auth", Msg: "Waiting", Progress: 40, StartTime: 1006, EndTime: 1008, FirstRow: 6, LastRow: 7, Rows: 2},
	}, sections)

	// A report on the first row is found too.
	sections, err = openLines(t, []string{"~~~ a" + report("state=working:id=hook/a"), "output"}).Sections(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Section{{ID: "hook/a", State: "working", Progress: -1, StartTime: 1000, FirstRow: 0, LastRow: 1, Rows: 2}}, sections)
}

func TestSectionRanges(t *testing.T) {
	r := openSectionLog(t)
	ranges := func(id string) []RowRange {
		got, err := r.SectionRanges(t.Context(), id)
		require.NoError(t, err)
		return got
	}
	require.Equal(t, []RowRange{{1, 6}}, ranges("hook/a"), "includes records beneath, not hook/ab")
	require.Equal(t, []RowRange{{3, 5}}, ranges("hook/a/step"))
	require.Equal(t, []RowRange{{1, 8}}, ranges("hook"))
	require.Empty(t, ranges("hook/b"))
	require.Equal(t, []RowRange{{0, 9}}, ranges(""))
}

func TestSectionRangesAcrossRowGroups(t *testing.T) {
	lines := make([]string, rowGroupRows*4)
	for i := range lines {
		lines[i] = "x"
	}
	// hook/a opens near the end of group 0, the whole of group 1 is in a
	// record beneath it, and it closes in group 2, where a sibling opens
	// that runs to the end of group 3, which has no reports.
	lines[rowGroupRows-2] += report("state=working:id=hook/a")
	lines[rowGroupRows+1] += report("state=working:id=hook/a/step")
	lines[2*rowGroupRows+2] += report("state=done:id=hook/a/step") + report("state=done:id=hook/a") + report("state=working:id=hook/ab")
	r := openLines(t, lines)

	got, err := r.SectionRanges(t.Context(), "hook/a")
	require.NoError(t, err)
	require.Equal(t, []RowRange{{rowGroupRows - 2, 2*rowGroupRows + 2}}, got)

	got, err = r.SectionRanges(t.Context(), "hook/ab")
	require.NoError(t, err)
	require.Equal(t, []RowRange{{2*rowGroupRows + 2, 4 * rowGroupRows}}, got)

	sections, err := r.Sections(t.Context())
	require.NoError(t, err)
	opened, stepOpened, closed := int64(rowGroupRows-2), int64(rowGroupRows+1), int64(2*rowGroupRows+2)
	require.Equal(t, []Section{
		{ID: "hook/a", State: "done", Progress: -1, StartTime: 1000 + opened, EndTime: 1000 + closed, FirstRow: opened, LastRow: closed - 1, Rows: closed - opened},
		{ID: "hook/a/step", State: "done", Progress: -1, StartTime: 1000 + stepOpened, EndTime: 1000 + closed, FirstRow: stepOpened, LastRow: closed - 1, Rows: closed - stepOpened},
		{ID: "hook/ab", State: "working", Progress: -1, StartTime: 1000 + closed, FirstRow: closed, LastRow: 4*rowGroupRows - 1, Rows: 4*rowGroupRows - closed},
	}, sections)
}

func TestSearchInSection(t *testing.T) {
	r := openSectionLog(t)
	// Context stops at the section's edges.
	require.Equal(t, []found{
		{Row: 2, Before: []int64{1}, After: []int64{3, 4}},
		{Row: 4, Before: []int64{2, 3}, After: []int64{5}},
	}, search(t, r, SearchOptions{Pattern: "error", Section: "hook/a", BeforeContext: 2, AfterContext: 2}))
	require.Equal(t, []found{{Row: 7, Before: []int64{6}}}, search(t, r, SearchOptions{Pattern: "error", Section: "hook/ab", BeforeContext: 2, AfterContext: 2}))
	require.Equal(t, []found{{Row: 4}, {Row: 2}}, search(t, r, SearchOptions{Pattern: "error", Section: "hook/a", Reverse: true}))
	require.Empty(t, search(t, r, SearchOptions{Pattern: "error", Section: "hook/b"}))
}

func TestParseProgramStatusSpecEdgeCases(t *testing.T) {
	// Unterminated report on a truncated line must not fabricate a root report.
	truncated := "\x1b_bk;t=1\a" + strings.Repeat("a", 30) + "\x1b]7501;state=working:id=hook/a\x1b\\\n"
	entries := parseAll(t, truncated, 55)
	require.Len(t, entries, 1)
	require.Empty(t, entries[0].Reports)
	require.Empty(t, entries[0].Section)

	// An aborted report before another escape sequence must preserve the next ESC
	// so stripANSI removes the following CSI color code cleanly.
	aborted := "\x1b_bk;t=1\ahi \x1b]7501;state=working:id=hook/a\x1b[31mred\x1b[0m\n"
	entries = parseAll(t, aborted, DefaultMaxLineBytes)
	require.Equal(t, []Entry{{Row: 0, Timestamp: 1, Content: "hi red"}}, entries)

	// Malformed id (illegal byte or explicit empty id) must discard the report,
	// never fall back to the root record and clear open sections.
	badClear := "\x1b_bk;t=1\a~~~ a" + report("state=working:id=hook/a") + "\n" +
		"\x1b_bk;t=2\astill a" +
		report("state=clear:id=hook/bad!id") +
		report("state=clear:id=") +
		report("state=done:id=hook/a:msg=bad!base64") +
		report("state=done:id=hook/a:msg=QQ=====") +
		report("state=done:id=hook/a:msg=/w==") + // invalid UTF-8 0xff
		report("state=done:id=hook/a:title=AQ==") + // control char in title
		report("?") +
		report("state=done:id=hook/a:seventeencharkeys=1") +
		report("state=done:id=hook/a:app="+strings.Repeat("x", 33)) + "\n"
	entries = parseAll(t, badClear, DefaultMaxLineBytes)
	require.Len(t, entries, 2)
	require.Equal(t, "hook/a", entries[1].Section)
	require.Empty(t, entries[1].Reports)

	// Length boundaries: 128-byte id accepted, 129-byte rejected;
	// 2048-byte decoded msg accepted, 2049-byte (2732 unpadded base64) rejected.
	id128 := strings.Repeat("a", 31) + "/" + strings.Repeat("b", 31) + "/" + strings.Repeat("c", 31) + "/" + strings.Repeat("d", 32)
	require.Len(t, id128, 128)
	id129 := id128 + "e"
	_, ok := parseReport("state=working:id=" + id128)
	require.True(t, ok)
	_, ok = parseReport("state=working:id=" + id129)
	require.False(t, ok)

	msg2048 := strings.Repeat("QUFB", 682) + "QVE=" // 2046 + 2 = 2048 bytes decoded
	msg2049 := strings.Repeat("A", 2732)            // 2732 unpadded base64 chars = 2049 bytes decoded
	parsed, ok := parseReport("state=working:msg=" + msg2048)
	require.True(t, ok)
	require.Len(t, parsed.Msg, 2048)
	_, ok = parseReport("state=working:msg=" + msg2049)
	require.False(t, ok)

	// Unpadded base64 is accepted; repeated progress resets to -1 when invalid.
	parsed, ok = parseReport("state=working:id=hook/a:msg=UnVubmluZw:progress=50:progress=bad")
	require.True(t, ok)
	require.Equal(t, "Running", parsed.Msg)
	require.Equal(t, int32(-1), parsed.Progress)

	// Report-only log with no text yields no empty rows and no sections.
	reportOnly := "\x1b_bk;t=1\a" + report("state=working:id=hook/a") + "\n" +
		"\x1b_bk;t=2\a" + report("state=done:id=hook/a") + "\n"
	require.Empty(t, parseAll(t, reportOnly, DefaultMaxLineBytes))
}

func TestSectionTreeHierarchyInheritanceAndPruning(t *testing.T) {
	r := openLines(t, []string{
		// Root sets app; descendants inherit it unless they override.
		"start" + report("state=working:app=buildkite-agent"),
		"~~~ deploy" + report("state=working:id=deploy"),
		"~~~ us-east" + report("state=working:id=deploy/us-east:app=terraform"),
		// Root report and parent progress update must not mask open child deploy/us-east.
		"apply 1" + report("state=working:app=buildkite-agent:msg=YnVzeQ==") + report("state=working:id=deploy:progress=50"),
		"apply 2" + report("state=working:id=deploy/us-east/plan:progress=80"),
		// Targeted clear closes deploy/us-east subtree while leaving deploy open.
		"after us-east" + report("state=clear:id=deploy/us-east"),
		// Zero-row record (opens and closes before any row gets its section) is pruned.
		"noop" + report("state=working:id=hook/empty") + report("state=error:id=hook/empty"),
		// Idle closes deploy; sibling hook/b stays open until EOF.
		"~~~ b" + report("state=idle:id=deploy") + report("state=working:id=hook/b"),
		"b output",
	})

	// Row 3 (apply 1) stayed inside deploy/us-east despite root + parent updates.
	ranges, err := r.SectionRanges(t.Context(), "deploy/us-east/")
	require.NoError(t, err)
	require.Equal(t, []RowRange{{2, 5}}, ranges)

	// A bare "/" must not match the whole log.
	slashRanges, err := r.SectionRanges(t.Context(), "/")
	require.NoError(t, err)
	require.Empty(t, slashRanges)

	sections, err := r.Sections(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Section{
		{ID: "deploy", State: "idle", App: "buildkite-agent", Progress: -1, StartTime: 1001, EndTime: 1007, FirstRow: 1, LastRow: 6, Rows: 6},
		{ID: "deploy/us-east", State: "working", App: "terraform", Progress: -1, StartTime: 1002, EndTime: 1005, FirstRow: 2, LastRow: 4, Rows: 3},
		{ID: "deploy/us-east/plan", State: "working", App: "terraform", Progress: 80, StartTime: 1004, EndTime: 1005, FirstRow: 4, LastRow: 4, Rows: 1},
		{ID: "hook/b", State: "working", App: "buildkite-agent", Progress: -1, StartTime: 1007, FirstRow: 7, LastRow: 8, Rows: 2},
	}, sections)
}

func TestSectionsParentReportedAfterChildAndNoReports(t *testing.T) {
	// Parent reported only after child still rolls up child rows, matching SectionRanges.
	r := openLines(t, []string{
		"~~~ step" + report("state=working:id=hook/a/step"),
		"step line",
		"done" + report("state=done:id=hook/a/step") + report("state=error:id=hook/a:msg=ZmFpbGVk"),
	})
	sections, err := r.Sections(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Section{
		{ID: "hook/a/step", State: "done", Progress: -1, StartTime: 1000, EndTime: 1002, FirstRow: 0, LastRow: 1, Rows: 2},
		{ID: "hook/a", State: "error", Msg: "failed", Progress: -1, StartTime: 1002, EndTime: 1002, FirstRow: 0, LastRow: 1, Rows: 2},
	}, sections)

	// Empty log and multi-group report-free log return no sections.
	emptySections, err := openLines(t, nil).Sections(t.Context())
	require.NoError(t, err)
	require.Empty(t, emptySections)

	plain := make([]string, rowGroupRows+5)
	for i := range plain {
		plain[i] = "plain"
	}
	noReportSections, err := openLines(t, plain).Sections(t.Context())
	require.NoError(t, err)
	require.Empty(t, noReportSections)
}
