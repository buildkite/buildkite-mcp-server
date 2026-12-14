// Package joblogs converts Buildkite job logs to Parquet and queries them.
package joblogs

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"iter"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DefaultMaxLineBytes is the longest log line kept before truncation.
const DefaultMaxLineBytes = 1024 * 1024

const truncationSuffix = "... [truncated]"

// oscStart begins the timestamp the agent writes before each line: ESC _ bk;t=<ms> BEL.
var oscStart = []byte("\x1b_bk;t=")

// Parse reads a raw job log and yields one entry per line, in order. Each
// entry carries the agent's timestamp, when present, and its text with ANSI
// codes and surrounding whitespace removed. Lines longer than maxLineBytes
// are truncated and end in "... [truncated]". Non-positive maxLineBytes uses
// DefaultMaxLineBytes.
//
// Program status reports (OSC 7501) are removed from the text and returned
// in Entry.Reports. A line that holds only reports yields no entry: its
// reports move to the next entry, or to the previous one at the end of the
// log. Entry.Section is the innermost record open after the entry's reports.
func Parse(r io.Reader, maxLineBytes int) iter.Seq2[Entry, error] {
	if maxLineBytes <= 0 {
		maxLineBytes = DefaultMaxLineBytes
	}
	return func(yield func(Entry, error) bool) {
		br := bufio.NewReaderSize(r, 64*1024)
		tracker := newStatusTree()
		var (
			pending []Report
			prev    *Entry
			row     int64
		)
		for lineNumber := 1; ; lineNumber++ {
			line, err := readLine(br, maxLineBytes)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				yield(Entry{}, fmt.Errorf("read log line %d: %w", lineNumber, err))
				return
			}
			entry, reports := parseLine(line)
			if entry.Content == "" && len(reports) > 0 {
				pending = append(pending, reports...)
				continue
			}
			pending = append(pending, reports...)
			entry.Reports, pending = pending, nil
			for _, report := range entry.Reports {
				tracker.applyLive(report)
			}
			entry.Row = row
			entry.Section = tracker.activeSection()
			row++
			// Hold each entry back one line, so trailing reports can join it.
			if prev != nil && !yield(*prev, nil) {
				return
			}
			prev = &entry
		}
		if prev != nil {
			prev.Reports = append(prev.Reports, pending...)
			yield(*prev, nil)
		}
	}
}

// readLine returns the next line without its line ending, truncated to
// maxBytes. It returns io.EOF when no lines remain.
func readLine(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	truncated := false
	for {
		fragment, err := br.ReadSlice('\n')
		if !truncated {
			// Keep two extra bytes so a line of exactly maxBytes plus "\r\n" is not truncated.
			keep := min(len(fragment), maxBytes+2-len(line))
			line = append(line, fragment[:keep]...)
			truncated = keep < len(fragment)
		}
		switch {
		case err == nil:
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(line) == 0 {
				return nil, io.EOF
			}
		default:
			return nil, err
		}
		break
	}

	line = bytes.TrimSuffix(line, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) > maxBytes {
		if maxBytes <= len(truncationSuffix) {
			line = []byte(truncationSuffix[:maxBytes])
		} else {
			cut := maxBytes - len(truncationSuffix)
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			line = append(line[:cut], truncationSuffix...)
		}
	}
	return line, nil
}

// parseLine returns a line's first timestamp, its text from every
// timestamped piece, and the reports it holds. Output written in several
// chunks has a timestamp before each chunk.
func parseLine(line []byte) (Entry, []Report) {
	if !bytes.Contains(line, oscStart) {
		rest, reports := extractReports(line, 0)
		return Entry{Content: cleanContent(rest)}, reports
	}

	var (
		entry   Entry
		text    []byte
		reports []Report
		seen    bool
	)
	for i, piece := range bytes.Split(line, oscStart) {
		var timestamp int64
		if i > 0 {
			before, after, ok := bytes.Cut(piece, []byte{'\a'})
			if !ok {
				// Unterminated: put the marker back for stripANSI to remove.
				text = append(text, oscStart...)
			} else {
				piece = after
				timestamp, _ = strconv.ParseInt(string(before), 10, 64)
				if !seen {
					entry.Timestamp, seen = timestamp, true
				}
			}
		}
		rest, found := extractReports(piece, timestamp)
		text = append(text, rest...)
		reports = append(reports, found...)
	}
	entry.Content = cleanContent(text)
	return entry, reports
}

func cleanContent(b []byte) string {
	return strings.TrimSpace(stripANSI(b))
}

// stripANSI removes terminal escape sequences: CSI (ESC [ ... letter), OSC
// (ESC ] ... BEL or ESC \), DCS, SOS, PM, and APC (ESC P/X/^/_ ... ESC \),
// and two-byte escapes. Incomplete sequences are dropped.
func stripANSI(b []byte) string {
	if bytes.IndexByte(b, 0x1b) == -1 {
		return string(b)
	}

	var out strings.Builder
	out.Grow(len(b))
	for i := 0; i < len(b); {
		if b[i] != 0x1b {
			out.WriteByte(b[i])
			i++
			continue
		}
		i++
		if i >= len(b) {
			break
		}
		switch b[i] {
		case '[':
			i++
			for i < len(b) && (isDigit(b[i]) || b[i] == ';' || b[i] == ':' || b[i] == '?' || b[i] == ' ') {
				i++
			}
			if i < len(b) && isLetter(b[i]) {
				i++
			}
		case ']':
			i = skipToTerminator(b, i+1, true)
		case 'P', 'X', '^', '_':
			i = skipToTerminator(b, i+1, false)
		default:
			i++
		}
	}
	return out.String()
}

// skipToTerminator returns the index after the next ESC \ (or BEL, when
// allowed) at or after i, or len(b) when there is none.
func skipToTerminator(b []byte, i int, allowBEL bool) int {
	for ; i < len(b); i++ {
		if allowBEL && b[i] == '\a' {
			return i + 1
		}
		if b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\' {
			return i + 2
		}
	}
	return i
}

func isDigit(c byte) bool  { return '0' <= c && c <= '9' }
func isLetter(c byte) bool { return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') }
