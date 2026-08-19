package publish

import (
	"bytes"
	"context"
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

func onPublish() config.Publish {
	t, s, c := true, true, true
	return config.Publish{Inline: &t, Summary: &s, CommitStatus: &c}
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, h, st, onPublish())
	second := addedFinding()
	second.Fingerprint = "fp-ok"
	second.Path = "pkg/ok.go"
	second.Line = 3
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, h, st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, h, st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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
	p2 := newPublisher(t, muxOK(cap2, nil), st, onPublish())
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
	p := newPublisher(t, muxOK(cap, nil), st, onPublish())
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

	p2 := newPublisher(t, muxOK(&captured{}, nil), openStore(t), onPublish())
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
	p3 := newPublisher(t, muxOK(cap3, nil), openStore(t), onPublish())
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
	cfg := onPublish()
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
	cfg := onPublish()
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
	p := newPublisher(t, h, st, onPublish())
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
	p := NewGitLab(newClient(t, srv), st, onPublish(), log)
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
