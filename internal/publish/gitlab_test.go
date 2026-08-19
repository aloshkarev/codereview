package publish

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

const testToken = "glpat-super-secret-test-token-do-not-leak"

type captured struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies [][]byte
}

func (c *captured) add(r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	c.reqs = append(c.reqs, r.Clone(r.Context()))
	c.bodies = append(c.bodies, body)
}

func (c *captured) methods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.reqs))
	for i, r := range c.reqs {
		out[i] = r.Method + " " + r.URL.Path
	}
	return out
}

func (c *captured) find(method, substr string) (path string, body []byte, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, r := range c.reqs {
		if r.Method == method && strings.Contains(r.URL.Path, substr) {
			return r.URL.Path, c.bodies[i], true
		}
	}
	return "", nil, false
}

func (c *captured) count(method, substr string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.reqs {
		if r.Method == method && strings.Contains(r.URL.Path, substr) {
			n++
		}
	}
	return n
}

func (c *captured) summaryBodies() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for i, r := range c.reqs {
		if strings.Contains(r.URL.Path, "/discussions") {
			continue
		}
		if !strings.Contains(r.URL.Path, "/notes") {
			continue
		}
		if r.Method != http.MethodPost && r.Method != http.MethodPut {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(c.bodies[i], &m); err != nil {
			continue
		}
		if s, ok := m["body"].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func lastSummaryBody(t *testing.T, cap *captured) string {
	t.Helper()
	bodies := cap.summaryBodies()
	if len(bodies) == 0 {
		t.Fatalf("missing summary note: %v", cap.methods())
	}
	return bodies[len(bodies)-1]
}

func notInlineSectionLists(t *testing.T, body, title string) {
	t.Helper()
	idx := strings.Index(strings.ToLower(body), "## not posted inline")
	if idx < 0 {
		t.Fatalf("missing Not posted inline heading:\n%s", body)
	}
	section := body[idx:]
	if end := strings.Index(section[2:], "\n## "); end >= 0 {
		section = section[:end+2]
	}
	if strings.Contains(section, "\nNone.") && !strings.Contains(section, title) {
		t.Fatalf("not-inline section says None. and omits %q:\n%s", title, body)
	}
	if !strings.Contains(section, title) {
		t.Fatalf("not-inline section missing %q:\n%s", title, body)
	}
}

func decodeJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("json: %v body=%s", err, body)
	}
	return m
}

func positionOf(t *testing.T, body []byte) map[string]any {
	t.Helper()
	m := decodeJSON(t, body)
	pos, ok := m["position"].(map[string]any)
	if !ok {
		t.Fatalf("missing position in %s", body)
	}
	return pos
}

func jsonNum(v any) string {
	switch n := v.(type) {
	case float64:
		return fmt.Sprintf("%.0f", n)
	default:
		return fmt.Sprint(v)
	}
}

func newClient(t *testing.T, srv *httptest.Server) *gitlab.Client {
	t.Helper()
	cl, err := gitlab.New(config.GitLab{
		URL:     srv.URL,
		Timeout: config.Duration(5 * time.Second),
	}, testToken)
	if err != nil {
		t.Fatalf("gitlab.New: %v", err)
	}
	return cl
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func onPublish(t *testing.T) config.Publish {
	t.Helper()
	on, s, c := true, true, true
	return config.Publish{
		Inline: &on, Summary: &s, CommitStatus: &c,
		Artifacts: config.Artifacts{Dir: t.TempDir()},
	}
}

func logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func baseReport(findings ...model.Finding) *report.Report {
	return &report.Report{
		ProjectPath: "group/proj",
		MRIID:       7,
		Refs: model.DiffRefs{
			BaseSHA:  "baseaaa",
			StartSHA: "startbbb",
			HeadSHA:  "headccc",
		},
		GeneratedAt: time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC),
		ToolVersion: "crev-test",
		Findings:    findings,
	}
}

func addedFinding() model.Finding {
	return model.Finding{
		RuleID:         "sec.token",
		Category:       "security",
		Title:          "hardcoded token",
		Description:    "token assigned from a literal",
		Severity:       model.SeverityCritical,
		Confidence:     0.9,
		Path:           "pkg/auth.go",
		Line:           12,
		InlineEligible: true,
		Fingerprint:    "fp-added",
		Evidence: []model.EvidenceSpan{{
			Path: "pkg/auth.go", StartLine: 12, EndLine: 12, Snippet: `token := "***"`,
		}},
	}
}

func removedFinding() model.Finding {
	return model.Finding{
		RuleID:         "dead.code",
		Category:       "correctness",
		Title:          "removed guard",
		Description:    "nil check deleted",
		Severity:       model.SeverityMajor,
		Confidence:     0.8,
		Path:           "pkg/old.go",
		OldLine:        40,
		InlineEligible: false,
		Fingerprint:    "fp-removed",
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func discussionJSON(id string, noteID int, body string) string {
	return fmt.Sprintf(`{"id":%q,"notes":[{"id":%d,"body":%s}]}`, id, noteID, mustJSON(body))
}

func noteJSON(id int, body string) []byte {
	return []byte(fmt.Sprintf(`{"id":%d,"body":%s}`, id, mustJSON(body)))
}

func statusJSON() []byte {
	return []byte(`{"id":1,"sha":"headccc","status":"success","name":"crev"}`)
}

func newPublisher(t *testing.T, h http.Handler, st *store.Store, cfg config.Publish) Publisher {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewGitLab(newClient(t, srv), st, cfg, logger())
}

func muxOK(cap *captured, extra func(http.ResponseWriter, *http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.add(r)
		if extra != nil && extra(w, r) {
			return
		}
		p := r.URL.Path
		switch {
		case r.Method == http.MethodPost && strings.Contains(p, "/discussions") && !strings.Contains(p, "/notes"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(discussionJSON("disc-1", 42, "ok")))
		case r.Method == http.MethodPut && strings.Contains(p, "/discussions/") && strings.Contains(p, "/notes/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(noteJSON(42, "updated"))
		case r.Method == http.MethodPut && strings.Contains(p, "/discussions/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(discussionJSON("disc-1", 42, "resolved")))
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/discussions"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && strings.Contains(p, "/notes") && !strings.Contains(p, "/discussions"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(noteJSON(99, "summary"))
		case r.Method == http.MethodPut && strings.Contains(p, "/notes/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(noteJSON(99, "summary"))
		case r.Method == http.MethodPost && strings.Contains(p, "/statuses/"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(statusJSON())
		default:
			http.NotFound(w, r)
		}
	})
}

func TestPublishAddedLineSendsNewLineOmitsOldLine(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	out, err := p.Publish(context.Background(), baseReport(addedFinding()))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.InlineCreated != 1 {
		t.Errorf("InlineCreated = %d", out.InlineCreated)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("discussion POSTs = %v", cap.methods())
	}
	_, body, ok := cap.find(http.MethodPost, "/discussions")
	if !ok {
		t.Fatal("missing discussion POST")
	}
	pos := positionOf(t, body)
	for k, want := range map[string]string{
		"base_sha":      "baseaaa",
		"start_sha":     "startbbb",
		"head_sha":      "headccc",
		"new_path":      "pkg/auth.go",
		"old_path":      "pkg/auth.go",
		"position_type": "text",
	} {
		if fmt.Sprint(pos[k]) != want {
			t.Errorf("position.%s = %v, want %s", k, pos[k], want)
		}
	}
	if _, has := pos["old_line"]; has {
		t.Errorf("old_line present on added line: %v", pos["old_line"])
	}
	nl, ok := pos["new_line"]
	if !ok {
		t.Fatal("new_line missing")
	}
	if jsonNum(nl) != "12" {
		t.Errorf("new_line = %v, want 12", nl)
	}
}

func TestPublishRemovedLineSendsOldLineOmitsNewLine(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	_, err := p.Publish(context.Background(), baseReport(removedFinding()))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	_, body, ok := cap.find(http.MethodPost, "/discussions")
	if !ok {
		t.Fatal("missing discussion POST")
	}
	pos := positionOf(t, body)
	if _, has := pos["new_line"]; has {
		t.Errorf("new_line present on removed line: %v", pos["new_line"])
	}
	ol, ok := pos["old_line"]
	if !ok {
		t.Fatal("old_line missing")
	}
	if jsonNum(ol) != "40" {
		t.Errorf("old_line = %v, want 40", ol)
	}
}

func TestPublishLineNotInDiffMovesToSummaryAndContinues(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	nPost := 0
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/discussions") && !strings.Contains(r.URL.Path, "/notes") {
			nPost++
			if nPost == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"400 Bad request - Note {line_code} must be a valid line code of the current diff version"}`))
				return true
			}
		}
		return false
	})
	p := newPublisher(t, h, st, onPublish(t))
	second := addedFinding()
	second.Fingerprint = "fp-ok"
	second.Path = "pkg/ok.go"
	second.Line = 3
	second.Title = "ok finding"
	out, err := p.Publish(context.Background(), baseReport(addedFinding(), second))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.InlineSkipped < 1 {
		t.Errorf("InlineSkipped = %d, want >= 1", out.InlineSkipped)
	}
	if out.InlineCreated < 1 {
		t.Errorf("InlineCreated = %d, want the second finding posted", out.InlineCreated)
	}
	if cap.count(http.MethodPost, "/notes") < 1 {
		t.Error("expected summary note after line-not-in-diff skip")
	}
	note := lastSummaryBody(t, cap)
	notInlineSectionLists(t, note, addedFinding().Title)
	notInlineSectionLists(t, note, "pkg/auth.go")
	if !strings.Contains(strings.ToLower(note), "line not in diff") {
		t.Errorf("summary must name the skip reason:\n%s", note)
	}
	if strings.Contains(note, second.Title) && strings.Contains(strings.ToLower(note), "not posted inline") {
		sec := note[strings.Index(strings.ToLower(note), "## not posted inline"):]
		if strings.Contains(sec, second.Title) {
			t.Errorf("posted finding listed as not inline:\n%s", note)
		}
	}
}

func TestPublishSkipUnchangedFingerprintMakesNoDiscussionHTTP(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if err := st.RecordPublished(context.Background(), store.PublishedFinding{
		Fingerprint:  f.Fingerprint,
		ProjectPath:  "group/proj",
		MRIID:        7,
		DiscussionID: "disc-keep",
		NoteID:       5,
		Path:         f.Path,
		Line:         f.Line,
		Severity:     f.Severity,
		HeadSHA:      "headccc",
	}); err != nil {
		t.Fatalf("RecordPublished: %v", err)
	}
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	out, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.InlineSkipped != 1 {
		t.Errorf("InlineSkipped = %d", out.InlineSkipped)
	}
	if cap.count(http.MethodPost, "/discussions") != 0 || cap.count(http.MethodPut, "/discussions") != 0 {
		t.Errorf("unexpected discussion HTTP: %v", cap.methods())
	}
}

func TestPublishCreateRecordsIDsAndEmbedsMarker(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	f := addedFinding()
	_, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	got, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil {
		t.Fatalf("AlreadyPublished: %v", err)
	}
	if !ok {
		t.Fatal("finding not recorded")
	}
	if got.DiscussionID != "disc-1" || got.NoteID != 42 {
		t.Errorf("recorded ids = %s/%d", got.DiscussionID, got.NoteID)
	}
	_, body, _ := cap.find(http.MethodPost, "/discussions")
	m := decodeJSON(t, body)
	b, _ := m["body"].(string)
	if !strings.Contains(b, store.FingerprintMarker(f.Fingerprint)) {
		t.Errorf("posted body missing marker: %s", b)
	}
}

func TestPublishLineMovedUpdatesNotCreates(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if err := st.RecordPublished(context.Background(), store.PublishedFinding{
		Fingerprint:  f.Fingerprint,
		ProjectPath:  "group/proj",
		MRIID:        7,
		DiscussionID: "disc-keep",
		NoteID:       8,
		Path:         f.Path,
		Line:         3,
		Severity:     f.Severity,
		HeadSHA:      "old",
	}); err != nil {
		t.Fatalf("RecordPublished: %v", err)
	}
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	_, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if cap.count(http.MethodPost, "/discussions") != 0 {
		t.Errorf("created a second discussion: %v", cap.methods())
	}
	if cap.count(http.MethodPut, "/notes/") == 0 && cap.count(http.MethodPut, "/discussions/") == 0 {
		t.Errorf("expected update PUT, got %v", cap.methods())
	}
	_, body, ok := cap.find(http.MethodPut, "/notes/")
	if !ok {
		t.Fatalf("missing note PUT: %v", cap.methods())
	}
	m := decodeJSON(t, body)
	b, _ := m["body"].(string)
	if !strings.Contains(b, store.FingerprintMarker(f.Fingerprint)) {
		t.Errorf("update body dropped fingerprint marker: %s", b)
	}
}

func TestPublishFindingGoneResolvesThenConfirms(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if err := st.RecordPublished(context.Background(), store.PublishedFinding{
		Fingerprint:  f.Fingerprint,
		ProjectPath:  "group/proj",
		MRIID:        7,
		DiscussionID: "disc-gone",
		NoteID:       8,
		Path:         f.Path,
		Line:         f.Line,
		Severity:     f.Severity,
		HeadSHA:      "headccc",
	}); err != nil {
		t.Fatalf("RecordPublished: %v", err)
	}
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	out, err := p.Publish(context.Background(), baseReport())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.InlineResolved != 1 {
		t.Errorf("InlineResolved = %d", out.InlineResolved)
	}
	if cap.count(http.MethodDelete, "/discussions") != 0 {
		t.Error("discussion was deleted")
	}
	resolved := false
	cap.mu.Lock()
	for i, r := range cap.reqs {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/discussions/disc-gone") {
			m := map[string]any{}
			_ = json.Unmarshal(cap.bodies[i], &m)
			if v, ok := m["resolved"]; ok && fmt.Sprint(v) == "true" {
				resolved = true
			}
		}
	}
	cap.mu.Unlock()
	if !resolved {
		t.Errorf("expected resolved=true PUT, got %v", cap.methods())
	}
	got, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("AlreadyPublished: ok=%v err=%v", ok, err)
	}
	if got.Status != store.StatusResolved {
		t.Errorf("status = %s, want resolved", got.Status)
	}
}

func TestPublishReconcileFindingPresentMarkerFoundDoesNotDuplicate(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if _, err := st.DecideAndClaim(context.Background(), store.DecideInput{
		ProjectPath: "group/proj", MRIID: 7, HeadSHA: "headccc", Findings: []model.Finding{f},
	}); err != nil {
		t.Fatalf("DecideAndClaim: %v", err)
	}
	cap := &captured{}
	marker := store.FingerprintMarker(f.Fingerprint)
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/discussions") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[" + discussionJSON("disc-recovered", 77, "existing "+marker) + "]"))
			return true
		}
		return false
	})
	p := newPublisher(t, h, st, onPublish(t))
	_, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if cap.count(http.MethodPost, "/discussions") != 0 {
		t.Errorf("duplicate discussion POST: %v", cap.methods())
	}
	got, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("AlreadyPublished: ok=%v err=%v", ok, err)
	}
	if got.DiscussionID != "disc-recovered" || got.NoteID != 77 {
		t.Errorf("ids = %s/%d", got.DiscussionID, got.NoteID)
	}
}

func TestPublishReconcileFindingPresentMarkerMissingPostsOnce(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if _, err := st.DecideAndClaim(context.Background(), store.DecideInput{
		ProjectPath: "group/proj", MRIID: 7, HeadSHA: "headccc", Findings: []model.Finding{f},
	}); err != nil {
		t.Fatalf("DecideAndClaim: %v", err)
	}
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	_, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Errorf("discussion POSTs = %v", cap.methods())
	}
}

func TestPublishReconcileFindingGoneMarkerFoundResolves(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if _, err := st.DecideAndClaim(context.Background(), store.DecideInput{
		ProjectPath: "group/proj", MRIID: 7, HeadSHA: "headccc", Findings: []model.Finding{f},
	}); err != nil {
		t.Fatalf("DecideAndClaim: %v", err)
	}
	cap := &captured{}
	marker := store.FingerprintMarker(f.Fingerprint)
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/discussions") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[" + discussionJSON("disc-orphan", 11, "left over "+marker) + "]"))
			return true
		}
		return false
	})
	p := newPublisher(t, h, st, onPublish(t))
	out, err := p.Publish(context.Background(), baseReport())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.InlineResolved != 1 {
		t.Errorf("InlineResolved = %d", out.InlineResolved)
	}
	if cap.count(http.MethodPost, "/discussions") != 0 {
		t.Error("must not post while reconciling a disappeared finding")
	}
	got, ok, _ := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if !ok || got.Status != store.StatusResolved {
		t.Errorf("status = %+v", got)
	}
}

func TestPublishReconcileFindingGoneMarkerMissingConfirmsWithoutResolveHTTP(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if _, err := st.DecideAndClaim(context.Background(), store.DecideInput{
		ProjectPath: "group/proj", MRIID: 7, HeadSHA: "headccc", Findings: []model.Finding{f},
	}); err != nil {
		t.Fatalf("DecideAndClaim: %v", err)
	}
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	_, err := p.Publish(context.Background(), baseReport())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	for _, m := range cap.methods() {
		if strings.Contains(m, "PUT ") && strings.Contains(m, "/discussions/") {
			t.Errorf("unexpected resolve HTTP: %v", cap.methods())
		}
	}
	got, ok, _ := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if !ok || got.Status != store.StatusResolved {
		t.Errorf("status = %+v", got)
	}
}

func TestPublishSummaryCreatesThenUpdatesInPlace(t *testing.T) {
	st := openStore(t)
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	rep := baseReport()
	out, err := p.Publish(context.Background(), rep)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if out.SummaryNoteID != 99 {
		t.Errorf("SummaryNoteID = %d", out.SummaryNoteID)
	}
	if cap.count(http.MethodPost, "/notes") != 1 {
		t.Errorf("create notes = %v", cap.methods())
	}
	cap2 := &captured{}
	p2 := newPublisher(t, muxOK(cap2, nil), st, onPublish(t))
	_, err = p2.Publish(context.Background(), rep)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if cap2.count(http.MethodPost, "/notes") != 0 {
		t.Errorf("second run created a note: %v", cap2.methods())
	}
	_, body, ok := cap2.find(http.MethodPut, "/notes/99")
	if !ok {
		t.Fatalf("missing PUT notes/99: %v", cap2.methods())
	}
	m := decodeJSON(t, body)
	b, _ := m["body"].(string)
	if !strings.HasPrefix(strings.TrimSpace(b), SummaryMarker) {
		t.Errorf("update body must start with marker: %s", b)
	}
}

func TestPublishCommitStatusSuccessAndFailure(t *testing.T) {
	st := openStore(t)
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	rep := baseReport()
	out, err := p.Publish(context.Background(), rep)
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	if out.CommitStatus != "success" {
		t.Errorf("CommitStatus = %s", out.CommitStatus)
	}
	_, body, ok := cap.find(http.MethodPost, "/statuses/")
	if !ok {
		t.Fatal("missing status POST")
	}
	m := decodeJSON(t, body)
	if fmt.Sprint(m["state"]) != "success" {
		t.Errorf("state = %v", m["state"])
	}
	if fmt.Sprint(m["name"]) != "crev" {
		t.Errorf("name = %v", m["name"])
	}
	desc, _ := m["description"].(string)
	if !strings.Contains(desc, "0") {
		t.Errorf("description should name counts: %s", desc)
	}

	p2 := newPublisher(t, muxOK(&captured{}, nil), openStore(t), onPublish(t))
	hot := baseReport(addedFinding())
	hot.GateFailed = true
	out, err = p2.Publish(context.Background(), hot)
	if err != nil {
		t.Fatalf("hot: %v", err)
	}
	if out.CommitStatus != "failed" {
		t.Errorf("CommitStatus = %s, want failed", out.CommitStatus)
	}

	cap3 := &captured{}
	p3 := newPublisher(t, muxOK(cap3, nil), openStore(t), onPublish(t))
	deg := baseReport()
	deg.Degraded = true
	deg.Incomplete = true
	deg.PassesPlanned = 3
	deg.PassesCompleted = 1
	_, err = p3.Publish(context.Background(), deg)
	if err != nil {
		t.Fatalf("degraded: %v", err)
	}
	_, body, _ = cap3.find(http.MethodPost, "/statuses/")
	m = decodeJSON(t, body)
	desc, _ = m["description"].(string)
	low := strings.ToLower(desc)
	if !strings.Contains(low, "incomplete") && !strings.Contains(low, "degraded") {
		t.Errorf("degraded description looks like a clean success: %s", desc)
	}
	if !strings.Contains(desc, "1") || !strings.Contains(desc, "3") {
		t.Errorf("description should name pass counts: %s", desc)
	}
}

func TestPublishDryRunMakesNoHTTPAndNoStoreWrites(t *testing.T) {
	st := openStore(t)
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		t.Errorf("HTTP called in dry-run: %s %s", r.Method, r.URL.Path)
		http.Error(w, "dry-run must not call GitLab", 500)
	}))
	t.Cleanup(srv.Close)
	cfg := onPublish(t)
	cfg.DryRun = true
	p := NewGitLab(newClient(t, srv), st, cfg, logger())
	out, err := p.Publish(context.Background(), baseReport(addedFinding()))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if called {
		t.Fatal("HTTP was called")
	}
	if _, ok, _ := st.AlreadyPublished(context.Background(), "group/proj", 7, "fp-added"); ok {
		t.Error("store wrote during dry-run")
	}
	if out.InlineCreated != 1 {
		t.Errorf("dry-run should report would-be create, got %d", out.InlineCreated)
	}
}

func TestPublishArtifactsWhenAPIUnreachable(t *testing.T) {
	st := openStore(t)
	dir := t.TempDir()
	cfg := onPublish(t)
	cfg.Artifacts = config.Artifacts{
		Dir: dir, CodeQuality: "cq.json", SAST: "sast.json", Markdown: "r.md", SASTSchemaVersion: "15.2.1",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	srv.Close()
	p := NewGitLab(newClient(t, srv), st, cfg, logger())
	out, err := p.Publish(context.Background(), baseReport(addedFinding()))
	if err == nil && len(out.Notes) == 0 {
		t.Fatal("expected API error in Notes or returned error")
	}
	if len(out.ArtifactsWritten) != 3 {
		t.Errorf("ArtifactsWritten = %v", out.ArtifactsWritten)
	}
	for _, path := range out.ArtifactsWritten {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing artifact %s: %v", path, err)
		}
	}
}

func TestPublish429IsFatalNotLineNotInDiff(t *testing.T) {
	st := openStore(t)
	cap := &captured{}
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/discussions") {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"Retry later"}`))
			return true
		}
		return false
	})
	p := newPublisher(t, h, st, onPublish(t))
	_, err := p.Publish(context.Background(), baseReport(addedFinding()))
	if err == nil {
		t.Fatal("429 must fail the run")
	}
	if tokenIn(err) {
		t.Error("error leaked the token")
	}
}

func TestPublishTokenNeverAppearsInErrorNoteOrLog(t *testing.T) {
	st := openStore(t)
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"invalid token ` + testToken + `"}`))
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p := NewGitLab(newClient(t, srv), st, onPublish(t), log)
	out, err := p.Publish(context.Background(), baseReport(addedFinding()))
	if err != nil && tokenIn(err) {
		t.Error("returned error leaked the token")
	}
	for _, n := range out.Notes {
		if strings.Contains(n, testToken) {
			t.Error("note leaked the token")
		}
	}
	if strings.Contains(logBuf.String(), testToken) {
		t.Error("log leaked the token")
	}
}

func tokenIn(err error) bool {
	return err != nil && strings.Contains(err.Error(), testToken)
}

func namedFinding(fp string, line int) model.Finding {
	f := addedFinding()
	f.Fingerprint = fp
	f.Line = line
	f.Title = fp
	f.Evidence = nil
	return f
}

func TestPublishNeverEligibleFindingListedInSummary(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	f := addedFinding()
	f.InlineEligible = false
	f.OldLine = 0
	f.Title = "out of diff"
	f.Fingerprint = "fp-ood"
	out, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if cap.count(http.MethodPost, "/discussions") != 0 {
		t.Errorf("must not post inline: %v", cap.methods())
	}
	if out.InlineCreated != 0 {
		t.Errorf("InlineCreated = %d", out.InlineCreated)
	}
	note := lastSummaryBody(t, cap)
	notInlineSectionLists(t, note, "out of diff")
	if !strings.Contains(strings.ToLower(note), "not eligible") {
		t.Errorf("summary must say why:\n%s", note)
	}
}

func TestPublishOtherCreateFailureListedInSummary(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/discussions") && !strings.Contains(r.URL.Path, "/notes") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"400 Bad request - position sha mismatch"}`))
			return true
		}
		return false
	})
	p := newPublisher(t, h, st, onPublish(t))
	f := addedFinding()
	f.Title = "sha mismatch finding"
	out, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.InlineFailed < 1 {
		t.Errorf("InlineFailed = %d, want >= 1", out.InlineFailed)
	}
	note := lastSummaryBody(t, cap)
	notInlineSectionLists(t, note, "sha mismatch finding")
	if !strings.Contains(strings.ToLower(note), "inline create failed") {
		t.Errorf("summary must name the create failure:\n%s", note)
	}
}

func TestPublishDemotedFindingDoesNotResolve(t *testing.T) {
	st := openStore(t)
	cap1 := &captured{}
	p1 := newPublisher(t, muxOK(cap1, nil), st, onPublish(t))
	f := addedFinding()
	if _, err := p1.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatalf("first: %v", err)
	}
	got, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok || got.DiscussionID == "" {
		t.Fatalf("first record: ok=%v %+v err=%v", ok, got, err)
	}

	demoted := f
	demoted.InlineEligible = false
	demoted.OldLine = 0
	cap2 := &captured{}
	p2 := newPublisher(t, muxOK(cap2, nil), st, onPublish(t))
	out, err := p2.Publish(context.Background(), baseReport(demoted))
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if out.InlineResolved != 0 {
		t.Errorf("InlineResolved = %d, demotion must not resolve", out.InlineResolved)
	}
	for _, m := range cap2.methods() {
		if strings.HasPrefix(m, "PUT ") && strings.Contains(m, "/discussions/") && !strings.Contains(m, "/notes/") {
			t.Errorf("resolve HTTP on demotion: %v", cap2.methods())
		}
	}
	note := lastSummaryBody(t, cap2)
	notInlineSectionLists(t, note, f.Title)
	got, ok, err = st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("second record: ok=%v err=%v", ok, err)
	}
	if got.Status == store.StatusResolved {
		t.Errorf("store status = %s, demoted finding is still present", got.Status)
	}
}

func TestPublishRenameSendsDistinctOldPath(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	p := newPublisher(t, muxOK(cap, nil), st, onPublish(t))
	f := addedFinding()
	f.Path = "pkg/new.go"
	f.Line = 4
	f.Title = "renamed file finding"
	f.Fingerprint = "fp-rename"
	rep := baseReport(f)
	rep.Change = &model.ChangeSet{Files: []model.FileChange{{
		OldPath: "pkg/old.go",
		NewPath: "pkg/new.go",
		Kind:    model.ChangeRenamed,
		Hunks: []model.Hunk{{
			Lines: []model.Line{{Kind: model.LineAdded, NewLine: 4, Text: "x"}},
		}},
	}}}
	if _, err := p.Publish(context.Background(), rep); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	_, body, ok := cap.find(http.MethodPost, "/discussions")
	if !ok {
		t.Fatal("missing discussion POST")
	}
	pos := positionOf(t, body)
	oldPath, _ := pos["old_path"].(string)
	newPath, _ := pos["new_path"].(string)
	if oldPath != "pkg/old.go" || newPath != "pkg/new.go" {
		t.Errorf("old_path=%q new_path=%q, want pkg/old.go -> pkg/new.go", oldPath, newPath)
	}
	if oldPath == newPath {
		t.Error("rename must not send old_path == new_path")
	}
}

func TestPublishInlineFalseResolvesGoneFindings(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if err := st.RecordPublished(context.Background(), store.PublishedFinding{
		Fingerprint:  f.Fingerprint,
		ProjectPath:  "group/proj",
		MRIID:        7,
		DiscussionID: "disc-gone",
		NoteID:       8,
		Path:         f.Path,
		Line:         f.Line,
		Severity:     f.Severity,
		HeadSHA:      "headccc",
	}); err != nil {
		t.Fatalf("RecordPublished: %v", err)
	}
	cfg := onPublish(t)
	off := false
	cfg.Inline = &off
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), st, cfg)
	out, err := p.Publish(context.Background(), baseReport())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.InlineResolved != 1 {
		t.Errorf("InlineResolved = %d", out.InlineResolved)
	}
	resolved := false
	cap.mu.Lock()
	for i, r := range cap.reqs {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/discussions/disc-gone") && !strings.Contains(r.URL.Path, "/notes/") {
			m := map[string]any{}
			_ = json.Unmarshal(cap.bodies[i], &m)
			if v, ok := m["resolved"]; ok && fmt.Sprint(v) == "true" {
				resolved = true
			}
		}
	}
	cap.mu.Unlock()
	if !resolved {
		t.Errorf("expected resolve HTTP, got %v", cap.methods())
	}
	got, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("AlreadyPublished: ok=%v err=%v", ok, err)
	}
	if got.Status != store.StatusResolved {
		t.Errorf("status = %s, want resolved", got.Status)
	}
}

func TestPublishInlineFalseListsNewFindingInSummary(t *testing.T) {
	cfg := onPublish(t)
	off := false
	cfg.Inline = &off
	cap := &captured{}
	p := newPublisher(t, muxOK(cap, nil), openStore(t), cfg)
	f := addedFinding()
	f.Title = "new while inline off"
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if cap.count(http.MethodPost, "/discussions") != 0 {
		t.Errorf("inline:false must not create discussions: %v", cap.methods())
	}
	note := lastSummaryBody(t, cap)
	notInlineSectionLists(t, note, f.Title)
	if !strings.Contains(strings.ToLower(note), "inline commenting disabled") {
		t.Errorf("summary must name the disable reason:\n%s", note)
	}
}

func TestPublishReconcileTwoDiscussionsSameMarkerTakesFirst(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if _, err := st.DecideAndClaim(context.Background(), store.DecideInput{
		ProjectPath: "group/proj", MRIID: 7, HeadSHA: "headccc", Findings: []model.Finding{f},
	}); err != nil {
		t.Fatalf("DecideAndClaim: %v", err)
	}
	cap := &captured{}
	marker := store.FingerprintMarker(f.Fingerprint)
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/discussions") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[" + discussionJSON("disc-one", 1, "first "+marker) + "," + discussionJSON("disc-two", 2, "second "+marker) + "]"))
			return true
		}
		return false
	})
	p := newPublisher(t, h, st, onPublish(t))
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if cap.count(http.MethodPost, "/discussions") != 0 {
		t.Errorf("must not post a third discussion: %v", cap.methods())
	}
	got, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("AlreadyPublished: ok=%v err=%v", ok, err)
	}
	if got.DiscussionID != "disc-one" || got.NoteID != 1 {
		t.Errorf("ids = %s/%d, want disc-one/1", got.DiscussionID, got.NoteID)
	}
}

func TestPublishDryRunReconcileDoesNotCountCreate(t *testing.T) {
	st := openStore(t)
	f := addedFinding()
	if _, err := st.DecideAndClaim(context.Background(), store.DecideInput{
		ProjectPath: "group/proj", MRIID: 7, HeadSHA: "headccc", Findings: []model.Finding{f},
	}); err != nil {
		t.Fatalf("DecideAndClaim: %v", err)
	}
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		t.Errorf("HTTP called in dry-run: %s %s", r.Method, r.URL.Path)
		http.Error(w, "dry-run must not call GitLab", 500)
	}))
	t.Cleanup(srv.Close)
	cfg := onPublish(t)
	cfg.DryRun = true
	p := NewGitLab(newClient(t, srv), st, cfg, logger())
	out, err := p.Publish(context.Background(), baseReport(f))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if called {
		t.Fatal("HTTP was called")
	}
	if out.InlineCreated != 0 {
		t.Errorf("dry-run reconcile must not count as create, InlineCreated=%d", out.InlineCreated)
	}
	if out.InlineUpdated != 1 {
		t.Errorf("dry-run reconcile present should count as update, InlineUpdated=%d", out.InlineUpdated)
	}
	got, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("AlreadyPublished: ok=%v err=%v", ok, err)
	}
	if got.DiscussionID != "" || got.Status != store.StatusClaimed {
		t.Errorf("dry-run wrote store: %+v", got)
	}
}

func TestPublishTwelvePushIdempotency(t *testing.T) {
	cap := &captured{}
	st := openStore(t)
	n := 0
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/discussions") && !strings.Contains(r.URL.Path, "/notes") {
			n++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(discussionJSON(fmt.Sprintf("disc-%d", n), 100+n, "ok")))
			return true
		}
		return false
	})
	p := newPublisher(t, h, st, onPublish(t))
	a := namedFinding("fp-A", 10)
	b := namedFinding("fp-B", 20)
	c := namedFinding("fp-C", 30)
	d := namedFinding("fp-D", 50)

	type push struct {
		findings []model.Finding
		wantPost int
		dismiss  string
	}
	pushes := []push{
		{[]model.Finding{a, b}, 2, ""},
		{[]model.Finding{a, b}, 2, ""},
		{[]model.Finding{namedFinding("fp-A", 40), b}, 2, ""},
		{[]model.Finding{namedFinding("fp-A", 40), c}, 3, ""},
		{[]model.Finding{namedFinding("fp-A", 40), c}, 3, ""},
		{[]model.Finding{namedFinding("fp-A", 40), c, d}, 4, ""},
		{[]model.Finding{namedFinding("fp-A", 40), c, d}, 4, ""},
		{[]model.Finding{namedFinding("fp-A", 40), c}, 4, ""},
		{[]model.Finding{namedFinding("fp-A", 40), c, d}, 4, ""},
		{[]model.Finding{namedFinding("fp-A", 40), c, d}, 4, "fp-C"},
		{[]model.Finding{namedFinding("fp-A", 40)}, 4, ""},
		{[]model.Finding{namedFinding("fp-A", 40)}, 4, ""},
	}
	ctx := context.Background()
	for i, step := range pushes {
		if step.dismiss != "" {
			if err := st.ConfirmDismissed(ctx, "group/proj", 7, step.dismiss); err != nil {
				t.Fatalf("push %d ConfirmDismissed: %v", i+1, err)
			}
		}
		rep := baseReport(step.findings...)
		if _, err := p.Publish(ctx, rep); err != nil {
			t.Fatalf("push %d: %v", i+1, err)
		}
		got := cap.count(http.MethodPost, "/discussions")
		if got != step.wantPost {
			t.Fatalf("push %d discussion POSTs = %d, want %d (%v)", i+1, got, step.wantPost, cap.methods())
		}
		assertLiveFindingsVisible(t, st, cap, rep, map[string]struct{}{"fp-C": {}})
	}
	if n := cap.count(http.MethodPost, "/discussions"); n != 4 {
		t.Errorf("discussion POSTs = %d, want 4", n)
	}
	if len(cap.reqs) != 33 {
		t.Errorf("total HTTP = %d, want 33 (%v)", len(cap.reqs), cap.methods())
	}
	t.Logf("twelve-push: discussion POSTs=%d total HTTP=%d", cap.count(http.MethodPost, "/discussions"), len(cap.reqs))
	posts := discussionCreateFingerprints(t, cap)
	for _, fp := range []string{"fp-A", "fp-B", "fp-C", "fp-D"} {
		if posts[fp] != 1 {
			t.Errorf("%s discussion POSTs = %d, want 1", fp, posts[fp])
		}
	}
}

func discussionCreateFingerprints(t *testing.T, cap *captured) map[string]int {
	t.Helper()
	cap.mu.Lock()
	defer cap.mu.Unlock()
	out := map[string]int{}
	for i, r := range cap.reqs {
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "/discussions") || strings.Contains(r.URL.Path, "/notes") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(cap.bodies[i], &m); err != nil {
			t.Fatalf("discussion POST json: %v", err)
		}
		body, _ := m["body"].(string)
		const prefix = "<!-- crev:fp="
		idx := strings.Index(body, prefix)
		if idx < 0 {
			t.Fatalf("discussion POST missing marker: %s", body)
		}
		rest := body[idx+len(prefix):]
		end := strings.Index(rest, " -->")
		if end < 0 {
			t.Fatalf("discussion POST malformed marker: %s", body)
		}
		out[rest[:end]]++
	}
	return out
}

func assertLiveFindingsVisible(t *testing.T, st *store.Store, cap *captured, rep *report.Report, dismissed map[string]struct{}) {
	t.Helper()
	note := lastSummaryBody(t, cap)
	idx := strings.Index(strings.ToLower(note), "## not posted inline")
	section := ""
	if idx >= 0 {
		section = note[idx:]
		if end := strings.Index(section[2:], "\n## "); end >= 0 {
			section = section[:end+2]
		}
	}
	for _, f := range rep.Findings {
		if _, skip := dismissed[f.Fingerprint]; skip {
			row, ok, err := st.AlreadyPublished(context.Background(), rep.ProjectPath, rep.MRIID, f.Fingerprint)
			if err == nil && ok && row.Status == store.StatusDismissed {
				continue
			}
			if _, still := dismissed[f.Fingerprint]; still && ok && row.Status == store.StatusDismissed {
				continue
			}
			if ok && row.Status == store.StatusDismissed {
				continue
			}
		}
		row, ok, err := st.AlreadyPublished(context.Background(), rep.ProjectPath, rep.MRIID, f.Fingerprint)
		if err != nil {
			t.Fatalf("AlreadyPublished %s: %v", f.Fingerprint, err)
		}
		if ok && row.Status == store.StatusDismissed {
			continue
		}
		hasThread := ok && row.DiscussionID != "" && row.Status != store.StatusResolved && row.Status != store.StatusDismissed
		inSummary := strings.Contains(section, f.Title)
		if !hasThread && !inSummary {
			t.Errorf("finding %s is invisible (store ok=%v status=%s ids=%s/%d):\n%s",
				f.Fingerprint, ok, row.Status, row.DiscussionID, row.NoteID, note)
		}
	}
}

func TestPublishAfterStaleOpenPruneDoesNotDuplicateDiscussion(t *testing.T) {
	cap := &captured{}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var (
		mu          sync.Mutex
		discussions []map[string]any
		nextID      = 0
	)
	h := muxOK(cap, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/discussions") && !strings.Contains(r.URL.Path, "/notes"):
			var payload map[string]any
			if err := json.Unmarshal(mustReadBody(t, r), &payload); err != nil {
				t.Fatalf("discussion POST json: %v", err)
			}
			body, _ := payload["body"].(string)
			mu.Lock()
			nextID++
			id := fmt.Sprintf("disc-%d", nextID)
			noteID := 100 + nextID
			discussions = append(discussions, map[string]any{
				"id": id,
				"notes": []map[string]any{{
					"id":   noteID,
					"body": body,
				}},
			})
			n := nextID
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(discussionJSON(id, noteID, body)))
			if n != 1 {
				t.Errorf("unexpected discussion POST #%d (duplicate)", n)
			}
			return true
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/discussions"):
			mu.Lock()
			raw, err := json.Marshal(discussions)
			mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return true
		default:
			return false
		}
	})
	p := newPublisher(t, h, st, onPublish(t))
	f := namedFinding("fp-stale", 12)
	rep := baseReport(f)

	if _, err := p.Publish(context.Background(), rep); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	before := cap.count(http.MethodPost, "/discussions")
	if before != 1 {
		t.Fatalf("discussion POSTs after first publish = %d, want 1 (%v)", before, cap.methods())
	}

	backdateOpenMergeRequest(t, path, rep.ProjectPath, rep.MRIID)
	n, err := st.PruneStaleOpenVerified(context.Background(), time.Unix(100, 0), func(context.Context, string, int) (store.MRState, error) {
		return store.MRStateOpened, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("still-open prune marked closed = %d, want 0", n)
	}
	left, err := st.PublishedFor(context.Background(), rep.ProjectPath, rep.MRIID)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		t.Fatalf("still-open prune dropped finding rows: %d", len(left))
	}

	getsBefore := cap.count(http.MethodGet, "/discussions")
	if getsBefore != 0 {
		t.Fatalf("first still-open publish GET /discussions = %d, want 0", getsBefore)
	}
	if _, err := p.Publish(context.Background(), rep); err != nil {
		t.Fatalf("second publish after prune: %v", err)
	}
	after := cap.count(http.MethodPost, "/discussions")
	if after != before {
		t.Fatalf("discussion POSTs after prune+republish = %d, want %d (no duplicate); methods=%v", after, before, cap.methods())
	}
	if cap.count(http.MethodGet, "/discussions") != 0 {
		t.Fatalf("still-open republish GET /discussions = %d, want 0; %v", cap.count(http.MethodGet, "/discussions"), cap.methods())
	}
	t.Logf("discussion POSTs before prune=%d after prune+republish=%d GET /discussions=%d HTTP=%v",
		before, after, cap.count(http.MethodGet, "/discussions"), cap.methods())
}

func TestPublishDismissedFindingNeverUnresolvesAfterPrune(t *testing.T) {
	cap, st, path, p := publishWithLiveDiscussions(t)
	f := namedFinding("fp-dismissed", 12)
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmDismissed(context.Background(), "group/proj", 7, f.Fingerprint); err != nil {
		t.Fatal(err)
	}
	pruneStillOpen(t, st, path, "group/proj", 7)
	shifted := namedFinding("fp-dismissed", 40)
	if _, err := p.Publish(context.Background(), baseReport(shifted)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("discussion POSTs = %d, want 1; %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
	if n := countResolvedFalse(t, cap); n != 0 {
		t.Fatalf("resolved=false PUTs = %d, want 0 (dismissed must not unresolve)", n)
	}
	row, ok, err := st.AlreadyPublished(context.Background(), "group/proj", 7, f.Fingerprint)
	if err != nil || !ok || row.Status != store.StatusDismissed {
		t.Fatalf("store after prune+shift: ok=%v status=%s err=%v", ok, row.Status, err)
	}
}

func TestPublishDeletedDiscussionDoesNotGetSecondComment(t *testing.T) {
	cap := &captured{}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var (
		mu          sync.Mutex
		discussions []map[string]any
	)
	h := muxOK(cap, liveDiscussionHandler(t, &mu, &discussions, nil))
	p := newPublisher(t, h, st, onPublish(t))
	f := namedFinding("fp-deleted", 12)
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("first POST = %d", cap.count(http.MethodPost, "/discussions"))
	}
	mu.Lock()
	discussions = nil
	mu.Unlock()
	tombstoneClosedAged(t, st, path, "group/proj", 7)
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("deleted discussion was re-posted: POSTs=%d methods=%v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
	if cap.count(http.MethodGet, "/discussions") != 1 {
		t.Fatalf("tombstone republish GET /discussions = %d, want 1; %v", cap.count(http.MethodGet, "/discussions"), cap.methods())
	}
}

func TestPublishDeletedDiscussionDoesNotRepostAfterClaimCrash(t *testing.T) {
	cap := &captured{}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu          sync.Mutex
		discussions []map[string]any
	)
	h := muxOK(cap, liveDiscussionHandler(t, &mu, &discussions, nil))
	p := newPublisher(t, h, st, onPublish(t))
	f := namedFinding("fp-deleted-crash", 12)
	rep := baseReport(f)
	if _, err := p.Publish(context.Background(), rep); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("first POST = %d", cap.count(http.MethodPost, "/discussions"))
	}
	mu.Lock()
	discussions = nil
	mu.Unlock()
	tombstoneClosedAged(t, st, path, rep.ProjectPath, rep.MRIID)
	in := store.DecideInput{
		ProjectPath: rep.ProjectPath,
		MRIID:       rep.MRIID,
		HeadSHA:     rep.Refs.HeadSHA,
		Findings:    []model.Finding{f},
	}
	decs, err := st.DecideAndClaim(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != store.ActionReconcile || !decs[0].RecoverOnly {
		t.Fatalf("claim after tombstone = %v recoverOnly=%v, want reconcile recover-only", decs[0].Action, len(decs) == 1 && decs[0].RecoverOnly)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(path)
	if err != nil {
		t.Fatalf("reopen after crash: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	p2 := newPublisher(t, h, st2, onPublish(t))
	if _, err := p2.Publish(context.Background(), rep); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("crash between claim and confirm re-posted deleted discussion: POSTs=%d methods=%v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
}

func TestPublishDeletedDiscussionDoesNotRepostAfterRepeatedClaim(t *testing.T) {
	cap := &captured{}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var (
		mu          sync.Mutex
		discussions []map[string]any
	)
	h := muxOK(cap, liveDiscussionHandler(t, &mu, &discussions, nil))
	p := newPublisher(t, h, st, onPublish(t))
	f := namedFinding("fp-deleted-retry", 12)
	rep := baseReport(f)
	if _, err := p.Publish(context.Background(), rep); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	discussions = nil
	mu.Unlock()
	tombstoneClosedAged(t, st, path, rep.ProjectPath, rep.MRIID)
	in := store.DecideInput{
		ProjectPath: rep.ProjectPath,
		MRIID:       rep.MRIID,
		HeadSHA:     rep.Refs.HeadSHA,
		Findings:    []model.Finding{f},
	}
	if _, err := st.DecideAndClaim(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(context.Background(), rep); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("repeated DecideAndClaim re-posted deleted discussion: POSTs=%d methods=%v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
}

func TestPublishNewFindingOnTombstonePostedOnce(t *testing.T) {
	cap, st, path, p := publishWithLiveDiscussions(t)
	old := namedFinding("fp-old-tombstone", 12)
	if _, err := p.Publish(context.Background(), baseReport(old)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("old finding POSTs = %d, want 1", cap.count(http.MethodPost, "/discussions"))
	}
	tombstoneClosedAged(t, st, path, "group/proj", 7)
	fresh := namedFinding("fp-new-tombstone", 20)
	if _, err := p.Publish(context.Background(), baseReport(fresh)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 2 {
		t.Fatalf("new finding on tombstone POSTs = %d, want 2 (exactly one new discussion); %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
	if _, err := p.Publish(context.Background(), baseReport(fresh)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 2 {
		t.Fatalf("second publish duplicated new tombstone finding: POSTs=%d %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
}

func TestPublishNewFindingOnTombstonePostedOnceAfterClaimCrash(t *testing.T) {
	cap, st, path, p := publishWithLiveDiscussions(t)
	old := namedFinding("fp-old-crash", 12)
	if _, err := p.Publish(context.Background(), baseReport(old)); err != nil {
		t.Fatal(err)
	}
	tombstoneClosedAged(t, st, path, "group/proj", 7)
	fresh := namedFinding("fp-new-crash", 20)
	in := store.DecideInput{
		ProjectPath: "group/proj",
		MRIID:       7,
		HeadSHA:     baseReport(fresh).Refs.HeadSHA,
		Findings:    []model.Finding{fresh},
	}
	decs, err := st.DecideAndClaim(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != store.ActionPost {
		t.Fatalf("claim new tombstone finding = %v, want post", decs[0].Action)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(path)
	if err != nil {
		t.Fatalf("reopen after crash: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	p2 := newPublisher(t, muxOK(cap, liveDiscussionHandler(t, new(sync.Mutex), new([]map[string]any), nil)), st2, onPublish(t))
	if _, err := p2.Publish(context.Background(), baseReport(fresh)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 2 {
		t.Fatalf("claim-crash of new tombstone finding POSTs=%d, want 2 (old + one new); %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
	if _, err := p2.Publish(context.Background(), baseReport(fresh)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 2 {
		t.Fatalf("republish after claim-crash duplicated: POSTs=%d %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
}

func TestPublishReopenedAbandonedMergeRequestTombstonesSecondLife(t *testing.T) {
	cap, st, path, p := publishWithLiveDiscussions(t)
	first := namedFinding("fp-life-1", 12)
	if _, err := p.Publish(context.Background(), baseReport(first)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("first-life POSTs = %d, want 1", cap.count(http.MethodPost, "/discussions"))
	}
	tombstoneClosedAged(t, st, path, "group/proj", 7)
	if err := st.MarkOpen(context.Background(), "group/proj", 7); err != nil {
		t.Fatal(err)
	}
	second := namedFinding("fp-life-2", 20)
	if _, err := p.Publish(context.Background(), baseReport(second)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 2 {
		t.Fatalf("second-life POSTs = %d, want 2; %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
	rows, err := st.PublishedFor(context.Background(), "group/proj", 7)
	if err != nil {
		t.Fatal(err)
	}
	published := 0
	for _, r := range rows {
		if r.Status == store.StatusPublished {
			published++
		}
	}
	if published != 1 {
		t.Fatalf("after reopen publish, published rows = %d, want 1 (second-life only)", published)
	}
	tombstoneClosedAged(t, st, path, "group/proj", 7)
	rows, err = st.PublishedFor(context.Background(), "group/proj", 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Status == store.StatusPublished {
			t.Fatalf("stranded second-life published row after second tombstone: %+v", r)
		}
	}
	if cap.count(http.MethodPost, "/discussions") != 2 {
		t.Fatalf("second tombstone re-posted: POSTs=%d %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
	if _, err := p.Publish(context.Background(), baseReport(second)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 2 {
		t.Fatalf("republish after second tombstone duplicated: POSTs=%d %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
}

func TestPublishResolvedDiscussionNotReopenedUnlessRegression(t *testing.T) {
	cap := &captured{}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var (
		mu          sync.Mutex
		discussions []map[string]any
	)
	h := muxOK(cap, liveDiscussionHandler(t, &mu, &discussions, nil))
	p := newPublisher(t, h, st, onPublish(t))
	f := namedFinding("fp-resolved", 12)
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(discussions) != 1 {
		mu.Unlock()
		t.Fatal("expected one discussion")
	}
	notes, _ := discussions[0]["notes"].([]map[string]any)
	notes[0]["resolved"] = true
	mu.Unlock()
	pruneStillOpen(t, st, path, "group/proj", 7)
	shifted := namedFinding("fp-resolved", 40)
	if _, err := p.Publish(context.Background(), baseReport(shifted)); err != nil {
		t.Fatal(err)
	}
	if n := countResolvedFalse(t, cap); n != 0 {
		t.Fatalf("line shift of published row sent resolved=false %d times; human-resolved thread must stay resolved", n)
	}
	if err := st.ConfirmResolved(context.Background(), "group/proj", 7, f.Fingerprint); err != nil {
		t.Fatal(err)
	}
	regressed := namedFinding("fp-resolved", 41)
	if _, err := p.Publish(context.Background(), baseReport(regressed)); err != nil {
		t.Fatal(err)
	}
	if n := countResolvedFalse(t, cap); n != 1 {
		t.Fatalf("regression resolved=false PUTs = %d, want 1; %v", n, cap.methods())
	}
}

func TestPublishNeverPublishedFindingPostedOnceAfterOpenPrune(t *testing.T) {
	cap, st, path, p := publishWithLiveDiscussions(t)
	if err := st.MarkOpen(context.Background(), "group/proj", 7); err != nil {
		t.Fatal(err)
	}
	pruneStillOpen(t, st, path, "group/proj", 7)
	f := namedFinding("fp-new", 12)
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("never-published POSTs = %d, want 1; %v", cap.count(http.MethodPost, "/discussions"), cap.methods())
	}
	if _, err := p.Publish(context.Background(), baseReport(f)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 1 {
		t.Fatalf("second publish duplicated never-published finding: %v", cap.methods())
	}
}

func TestPublishTombstoneReconcileListsDiscussionsOnce(t *testing.T) {
	cap := &captured{}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var (
		mu          sync.Mutex
		discussions []map[string]any
	)
	h := muxOK(cap, liveDiscussionHandler(t, &mu, &discussions, nil))
	p := newPublisher(t, h, st, onPublish(t))
	var findings []model.Finding
	for i := 0; i < 8; i++ {
		findings = append(findings, namedFinding(fmt.Sprintf("fp-many-%d", i), 10+i))
	}
	if _, err := p.Publish(context.Background(), baseReport(findings...)); err != nil {
		t.Fatal(err)
	}
	if cap.count(http.MethodPost, "/discussions") != 8 {
		t.Fatalf("first publish POSTs = %d, want 8", cap.count(http.MethodPost, "/discussions"))
	}
	tombstoneClosedAged(t, st, path, "group/proj", 7)
	getsBefore := cap.count(http.MethodGet, "/discussions")
	if _, err := p.Publish(context.Background(), baseReport(findings...)); err != nil {
		t.Fatal(err)
	}
	gets := cap.count(http.MethodGet, "/discussions") - getsBefore
	if gets != 1 {
		t.Fatalf("reconcile GET /discussions = %d, want 1 for 8 findings; %v", gets, cap.methods())
	}
	if cap.count(http.MethodPost, "/discussions") != 8 {
		t.Fatalf("tombstone republish POSTs = %d, want 8 (no duplicates)", cap.count(http.MethodPost, "/discussions"))
	}
	t.Logf("reconcile API cost: 8 findings GET /discussions before=unbounded(8) after=%d", gets)
}

func publishWithLiveDiscussions(t *testing.T) (*captured, *store.Store, string, Publisher) {
	t.Helper()
	cap := &captured{}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var (
		mu          sync.Mutex
		discussions []map[string]any
	)
	h := muxOK(cap, liveDiscussionHandler(t, &mu, &discussions, nil))
	return cap, st, path, newPublisher(t, h, st, onPublish(t))
}

func liveDiscussionHandler(t *testing.T, mu *sync.Mutex, discussions *[]map[string]any, onPost func()) func(http.ResponseWriter, *http.Request) bool {
	t.Helper()
	nextID := 0
	return func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/discussions") && !strings.Contains(r.URL.Path, "/notes"):
			var payload map[string]any
			if err := json.Unmarshal(mustReadBody(t, r), &payload); err != nil {
				t.Fatalf("discussion POST json: %v", err)
			}
			body, _ := payload["body"].(string)
			mu.Lock()
			nextID++
			id := fmt.Sprintf("disc-%d", nextID)
			noteID := 100 + nextID
			*discussions = append(*discussions, map[string]any{
				"id": id,
				"notes": []map[string]any{{
					"id":       noteID,
					"body":     body,
					"resolved": false,
				}},
			})
			n := nextID
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(discussionJSON(id, noteID, body)))
			if onPost != nil {
				onPost()
			}
			_ = n
			return true
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/discussions"):
			mu.Lock()
			raw, err := json.Marshal(*discussions)
			mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return true
		default:
			return false
		}
	}
}

func pruneStillOpen(t *testing.T, st *store.Store, path, project string, iid int) {
	t.Helper()
	backdateOpenMergeRequest(t, path, project, iid)
	n, err := st.PruneStaleOpenVerified(context.Background(), time.Unix(100, 0), func(context.Context, string, int) (store.MRState, error) {
		return store.MRStateOpened, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("still-open prune marked closed = %d", n)
	}
}

func tombstoneClosedAged(t *testing.T, st *store.Store, path, project string, iid int) {
	t.Helper()
	if err := st.MarkClosed(context.Background(), project, iid); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(context.Background(), `
UPDATE merge_requests SET closed_at = 1 WHERE project_path = ? AND mr_iid = ?
`, project, iid); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneOlderThan(context.Background(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("tombstone count = %d, want 1", n)
	}
}

func countResolvedFalse(t *testing.T, cap *captured) int {
	t.Helper()
	cap.mu.Lock()
	defer cap.mu.Unlock()
	n := 0
	for i, r := range cap.reqs {
		if r.Method != http.MethodPut || !strings.Contains(r.URL.Path, "/discussions/") || !strings.Contains(r.URL.Path, "/notes/") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(cap.bodies[i], &m); err != nil {
			continue
		}
		if v, ok := m["resolved"]; ok && fmt.Sprint(v) == "false" {
			n++
		}
	}
	return n
}

func backdateOpenMergeRequest(t *testing.T, path, project string, iid int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	res, err := db.ExecContext(context.Background(), `
UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ? AND mr_iid = ?
`, project, iid)
	if err != nil {
		t.Fatal(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("backdate last_seen_at: rows=%d, want 1", n)
	}
}

func mustReadBody(t *testing.T, r *http.Request) []byte {
	t.Helper()
	if r.Body == nil {
		return nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return b
}
