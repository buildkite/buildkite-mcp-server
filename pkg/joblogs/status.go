package joblogs

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"
)

// Report is one program status report (OSC 7501) found in a log line. The
// title field is validated but not kept. See
// https://www.superlogical.com/rex/docs/build/program-status.
type Report struct {
	ID        string // "" is the root record
	State     string // idle, working, done, blocked, error, or clear
	Kind      string // with blocked: permission, question, or auth
	App       string
	Msg       string // decoded
	Progress  int32  // -1 when absent
	Timestamp int64  // Unix ms of the line piece that carried it
}

var reportStart = []byte("\x1b]7501;")

var (
	reportID  = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}(/[A-Za-z0-9_.+-]{1,32}){0,7}$`)
	reportApp = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)
	pairValue = regexp.MustCompile(`^[A-Za-z0-9_.,+/=-]*$`)
)

// extractReports returns the reports in line, in order, and the line with
// every report removed. Malformed reports are removed but not returned.
func extractReports(line []byte, timestamp int64) (rest []byte, reports []Report) {
	if !bytes.Contains(line, reportStart) {
		return line, nil
	}
	for {
		start := bytes.Index(line, reportStart)
		if start == -1 {
			return append(rest, line...), reports
		}
		rest = append(rest, line[:start]...)
		body := line[start+len(reportStart):]
		end, next := len(body), len(body)
		if i := bytes.IndexAny(body, "\a\x1b"); i != -1 {
			end, next = i, i+1
			if body[i] == 0x1b && i+1 < len(body) && body[i+1] == '\\' {
				next = i + 2
			}
		}
		if r, ok := parseReport(string(body[:end])); ok {
			r.Timestamp = timestamp
			reports = append(reports, r)
		}
		line = body[next:]
	}
}

// parseReport parses a report body such as "state=done:id=build/test".
func parseReport(body string) (Report, bool) {
	// Feature detection queries and oversized reports are not status.
	if body == "?" || len(body) > 4096 {
		return Report{}, false
	}
	r := Report{Progress: -1}
	for pair := range strings.SplitSeq(body, ":") {
		key, value, ok := strings.Cut(pair, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" || len(key) > 16 || !pairValue.MatchString(value) {
			continue
		}
		switch key {
		case "state":
			r.State = value
		case "id":
			r.ID = value
		case "kind":
			r.Kind = value
		case "app":
			r.App = value
		case "progress":
			if p, err := strconv.ParseInt(value, 10, 32); err == nil && p >= 0 && p <= 100 {
				r.Progress = int32(p)
			}
		case "msg", "title":
			limit := 2732
			if key == "title" {
				limit = 256
			}
			if len(value) > limit {
				return Report{}, false
			}
			text, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
			if err != nil || strings.IndexFunc(string(text), isControl) != -1 {
				return Report{}, false
			}
			if key == "msg" {
				r.Msg = string(text)
			}
		}
	}
	switch r.State {
	case "idle", "working", "done", "blocked", "error", "clear":
	default:
		return Report{}, false
	}
	if r.ID != "" && !reportID.MatchString(r.ID) {
		return Report{}, false
	}
	if !reportApp.MatchString(r.App) {
		r.App = ""
	}
	switch r.Kind {
	case "permission", "question", "auth":
	default:
		r.Kind = ""
	}
	if r.State != "blocked" {
		r.Kind = ""
	}
	if r.State != "working" && r.State != "blocked" {
		r.Progress = -1
	}
	return r, true
}

func isControl(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r <= 0x9f)
}

// sectionTracker follows which records are open as reports arrive. A record
// is open while its last state is working or blocked.
type sectionTracker struct {
	open []string // ids in the order they opened; the last is innermost
}

func (t *sectionTracker) apply(r Report) {
	t.remove(r.ID, r.State == "clear")
	if r.State == "working" || r.State == "blocked" {
		t.open = append(t.open, r.ID)
	}
}

// remove drops id, and with subtree also every record beneath it. Clearing
// the root record (id "") drops everything.
func (t *sectionTracker) remove(id string, subtree bool) {
	kept := t.open[:0]
	for _, open := range t.open {
		if open == id || (subtree && (id == "" || strings.HasPrefix(open, id+"/"))) {
			continue
		}
		kept = append(kept, open)
	}
	t.open = kept
}

// section returns the innermost open record, or "" when none is open.
func (t *sectionTracker) section() string {
	if len(t.open) == 0 {
		return ""
	}
	return t.open[len(t.open)-1]
}
