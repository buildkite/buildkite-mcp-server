package joblogs

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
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

const maxReportSequenceBytes = 4096

var (
	reportID  = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}(/[A-Za-z0-9_.+-]{1,32}){0,7}$`)
	reportApp = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)
	pairValue = regexp.MustCompile(`^[A-Za-z0-9_.,+/=-]*$`)
)

// extractReports returns the reports in line, in order, and the line with
// every report removed. Malformed or unterminated reports are removed but not
// returned.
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
		i := bytes.IndexAny(body, "\a\x1b")
		if i == -1 {
			// Unterminated sequence (for example on a truncated line): drop it.
			return rest, reports
		}
		var (
			next       int
			terminated bool
		)
		switch {
		case body[i] == '\a':
			next, terminated = i+1, true
		case i+1 < len(body) && body[i+1] == '\\':
			next, terminated = i+2, true
		default:
			// Aborted by a new escape sequence: leave its leading ESC intact.
			next = i
		}
		if terminated && len(reportStart)+next <= maxReportSequenceBytes {
			if r, ok := parseReport(string(body[:i])); ok {
				r.Timestamp = timestamp
				reports = append(reports, r)
			}
		}
		line = body[next:]
	}
}

// parseReport parses a report body such as "state=done:id=build/test".
func parseReport(body string) (Report, bool) {
	// Feature detection queries and oversized reports are not status.
	if body == "?" || len(body) > maxReportSequenceBytes {
		return Report{}, false
	}
	r := Report{Progress: -1}
	seenID := false
	for pair := range strings.SplitSeq(body, ":") {
		key, value, ok := strings.Cut(pair, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" {
			continue
		}
		if len(key) > 16 {
			return Report{}, false
		}
		if !isLowerAlpha(key) {
			continue
		}
		if !pairValue.MatchString(value) {
			// A bad id must discard the report rather than fall back to root,
			// and bad state/base64 values discard the report per spec.
			switch key {
			case "state", "id", "msg", "title":
				return Report{}, false
			case "app":
				r.App = ""
			case "kind":
				r.Kind = ""
			case "progress":
				r.Progress = -1
			}
			continue
		}
		switch key {
		case "state":
			r.State = value
		case "id":
			seenID = true
			r.ID = value
		case "kind":
			r.Kind = value
		case "app":
			if len(value) > 32 {
				return Report{}, false
			}
			r.App = value
		case "progress":
			if p, err := strconv.ParseInt(value, 10, 32); err == nil && p >= 0 && p <= 100 {
				r.Progress = int32(p)
			} else {
				r.Progress = -1
			}
		case "msg", "title":
			maxEncoded, maxDecoded := 2732, 2048
			if key == "title" {
				maxEncoded, maxDecoded = 256, 192
			}
			if len(value) > maxEncoded {
				return Report{}, false
			}
			text, ok := decodeBase64Text(value, maxDecoded)
			if !ok {
				return Report{}, false
			}
			if key == "msg" {
				r.Msg = text
			}
		}
	}
	switch r.State {
	case "idle", "working", "done", "blocked", "error", "clear":
	default:
		return Report{}, false
	}
	if seenID && (len(r.ID) > 128 || !reportID.MatchString(r.ID)) {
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

func isLowerAlpha(s string) bool {
	for i := range len(s) {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func decodeBase64Text(value string, maxDecoded int) (string, bool) {
	var (
		raw []byte
		err error
	)
	if strings.ContainsRune(value, '=') {
		raw, err = base64.StdEncoding.DecodeString(value)
	} else {
		raw, err = base64.RawStdEncoding.DecodeString(value)
	}
	if err != nil || len(raw) > maxDecoded || !utf8.Valid(raw) {
		return "", false
	}
	text := string(raw)
	if strings.IndexFunc(text, isControl) != -1 {
		return "", false
	}
	return text, true
}

func isControl(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r <= 0x9f)
}

// statusTree holds program status records in the slash-delimited hierarchy
// defined by OSC 7501, rooted at "" (the root record). Parse uses it to track
// live open records; Sections uses it to accumulate history, inherit app from
// ancestors, roll up row bounds bottom-up, and prune unreported and zero-row
// nodes.
type statusTree struct {
	root     *statusNode
	seq      int
	reportNo int // global sequence number of the last applied history report
	reported bool
}

// openEnd is the endSeq of a record that is still open.
const openEnd = math.MaxInt

type statusNode struct {
	id       string
	seg      string
	parent   *statusNode
	children map[string]*statusNode
	order    []*statusNode

	reported bool
	open     bool
	openSeq  int
	seenSeq  int
	section  Section

	// firstSeq and endSeq are the report sequence numbers of the record's
	// first report and of the report that closed it (openEnd while open).
	// contained lists the records attached beneath this one by containment,
	// and attachedTo is the record that holds this one.
	firstSeq, endSeq int
	contained        []*statusNode
	attachedTo       *statusNode
	rolled           bool
}

func newStatusTree() *statusTree {
	return &statusTree{
		root: &statusNode{
			section: Section{Progress: -1, FirstRow: -1, LastRow: -1},
		},
	}
}

func (t *statusTree) node(id string) *statusNode {
	if id == "" {
		return t.root
	}
	cur := t.root
	for seg := range strings.SplitSeq(id, "/") {
		child := cur.children[seg]
		if child == nil {
			childID := seg
			if cur.id != "" {
				childID = cur.id + "/" + seg
			}
			child = &statusNode{
				id:      childID,
				seg:     seg,
				parent:  cur,
				section: Section{ID: childID, Progress: -1, FirstRow: -1, LastRow: -1},
			}
			if cur.children == nil {
				cur.children = map[string]*statusNode{}
			}
			cur.children[seg] = child
			cur.order = append(cur.order, child)
		}
		cur = child
	}
	return cur
}

func (t *statusTree) lookup(id string) *statusNode {
	if id == "" {
		return t.root
	}
	cur := t.root
	for seg := range strings.SplitSeq(id, "/") {
		cur = cur.children[seg]
		if cur == nil {
			return nil
		}
	}
	return cur
}

// applyLive updates the live open set as reports arrive during Parse.
func (t *statusTree) applyLive(r Report) {
	if r.State == "clear" {
		n := t.lookup(r.ID)
		if n == nil {
			return
		}
		if n == t.root {
			n.open = false
			n.children = nil
			n.order = nil
			return
		}
		n.detach()
		return
	}
	if r.State == "working" || r.State == "blocked" {
		n := t.node(r.ID)
		t.seq++
		n.open = true
		n.openSeq = t.seq
		return
	}
	if n := t.lookup(r.ID); n != nil {
		n.open = false
		n.pruneClosed()
	}
}

// detach removes n from its parent and prunes any newly empty closed ancestors.
func (n *statusNode) detach() {
	p := n.parent
	if p == nil {
		return
	}
	delete(p.children, n.seg)
	p.order = slices.DeleteFunc(p.order, func(c *statusNode) bool { return c == n })
	n.parent = nil
	p.pruneClosed()
}

func (n *statusNode) pruneClosed() {
	for cur := n; cur != nil && cur.parent != nil && !cur.open && len(cur.children) == 0; {
		p := cur.parent
		delete(p.children, cur.seg)
		p.order = slices.DeleteFunc(p.order, func(c *statusNode) bool { return c == cur })
		cur.parent = nil
		cur = p
	}
}

// activeSection returns the id of the active named open record, or "" when no
// named record is open. Open descendants always take precedence over their
// ancestors, so root reports never mask a named section and updating an open
// parent never masks an open child. Among unrelated open branches, the most
// recently updated open node wins.
func (t *statusTree) activeSection() string {
	node, _ := activeNamedNode(t.root)
	if node == nil {
		return ""
	}
	return node.id
}

func activeNamedNode(n *statusNode) (*statusNode, int) {
	var best *statusNode
	bestSeq := 0
	for _, child := range n.order {
		node, seq := activeNamedNode(child)
		if node != nil && seq > bestSeq {
			best, bestSeq = node, seq
		}
	}
	if best != nil {
		return best, bestSeq
	}
	if n.open && n.id != "" {
		return n, n.openSeq
	}
	return nil, 0
}

// applyHistory records a report into the tree during Sections without deleting
// cleared nodes so their last state and timestamps are preserved.
func (t *statusTree) applyHistory(r Report) {
	t.reportNo++
	if r.State == "clear" {
		if n := t.lookup(r.ID); n != nil {
			clearSubtree(n, r.Timestamp, t.reportNo)
		}
		return
	}
	n := t.node(r.ID)
	if !n.reported {
		t.seq++
		n.reported = true
		n.seenSeq = t.seq
		n.firstSeq = t.reportNo
		n.section.StartTime = r.Timestamp
		t.reported = true
	}
	s := &n.section
	s.State, s.Kind, s.App, s.Msg, s.Progress = r.State, r.Kind, r.App, r.Msg, r.Progress
	if r.State == "working" || r.State == "blocked" {
		n.open = true
		s.EndTime = 0
		n.endSeq = openEnd
	} else {
		n.open = false
		s.EndTime = r.Timestamp
		n.endSeq = t.reportNo
	}
}

func clearSubtree(n *statusNode, ts int64, seq int) {
	if n.reported && n.open {
		n.open = false
		n.section.EndTime = ts
		n.endSeq = seq
	}
	for _, child := range n.order {
		clearSubtree(child, ts, seq)
	}
}

// reaches reports whether b is a or one of a's id ancestors, following
// containment attachments upward as well.
func reaches(a, b *statusNode) bool {
outer:
	for cur := a; cur != nil; {
		for x := cur; x != nil; x = x.parent {
			if x == b {
				return true
			}
			if x.attachedTo != nil {
				cur = x.attachedTo
				continue outer
			}
		}
		return false
	}
	return false
}

// link nests records by containment. The agent opens some records around
// sibling records, so a record opened and closed while another was open is
// attached beneath it. Id hierarchy takes precedence: only reported records
// without a reported id ancestor are attached, with their id subtree, to the
// innermost named record that contains them. Parallel records, which overlap
// without one containing the other, do not nest.
func (t *statusTree) link() {
	var named, candidates []*statusNode
	var walk func(n *statusNode, reportedAncestor bool)
	walk = func(n *statusNode, reportedAncestor bool) {
		named = append(named, n)
		if n.id != "" && n.reported && !reportedAncestor {
			candidates = append(candidates, n)
		}
		for _, c := range n.order {
			walk(c, reportedAncestor || (n.id != "" && n.reported))
		}
	}
	walk(t.root, false)
	named = slices.DeleteFunc(named, func(n *statusNode) bool { return n.id == "" || !n.reported })
	slices.SortFunc(candidates, func(a, b *statusNode) int { return cmp.Compare(a.firstSeq, b.firstSeq) })

	for _, b := range candidates {
		var best *statusNode
		for _, a := range named {
			if a.firstSeq >= b.firstSeq || b.endSeq > a.endSeq || reaches(a, b) {
				continue
			}
			if best == nil || a.firstSeq > best.firstSeq {
				best = a
			}
		}
		if best != nil {
			b.attachedTo = best
			best.contained = append(best.contained, b)
		}
	}
}

// subtreeIDs adds the ids of n, its id descendants, and the records attached
// beneath any of them by containment to set.
func (n *statusNode) subtreeIDs(set map[string]struct{}) {
	if _, ok := set[n.id]; ok {
		return
	}
	set[n.id] = struct{}{}
	for _, c := range n.order {
		c.subtreeIDs(set)
	}
	for _, c := range n.contained {
		c.subtreeIDs(set)
	}
}

func (n *statusNode) addRow(row int64) {
	if n.section.FirstRow == -1 {
		n.section.FirstRow = row
	}
	n.section.LastRow = row
	n.section.Rows++
}

// sections finalizes the tree: inherits app top-down from nearest id
// ancestors, rolls up row bounds bottom-up from id descendants and contained
// records, prunes the root, unreported intermediate nodes, and zero-row nodes,
// and returns the remaining sections in first-reported order.
func (t *statusTree) sections() []Section {
	var kept []*statusNode
	var inherit func(n *statusNode, inheritedApp string)
	inherit = func(n *statusNode, inheritedApp string) {
		if n.section.App == "" {
			n.section.App = inheritedApp
		}
		for _, child := range n.order {
			inherit(child, n.section.App)
		}
	}
	inherit(t.root, "")

	var roll func(n *statusNode)
	roll = func(n *statusNode) {
		if n.rolled {
			return
		}
		n.rolled = true
		for _, child := range slices.Concat(n.order, n.contained) {
			roll(child)
			if child.section.Rows == 0 {
				continue
			}
			if n.section.FirstRow == -1 || child.section.FirstRow < n.section.FirstRow {
				n.section.FirstRow = child.section.FirstRow
			}
			if child.section.LastRow > n.section.LastRow {
				n.section.LastRow = child.section.LastRow
			}
			n.section.Rows += child.section.Rows
		}
		if n.id != "" && n.reported && n.section.Rows > 0 {
			kept = append(kept, n)
		}
	}
	roll(t.root)
	slices.SortFunc(kept, func(a, b *statusNode) int {
		return cmp.Compare(a.seenSeq, b.seenSeq)
	})
	if len(kept) == 0 {
		return nil
	}
	out := make([]Section, len(kept))
	for i, n := range kept {
		out[i] = n.section
	}
	return out
}
