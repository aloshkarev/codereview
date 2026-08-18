package context

import (
	gocontext "context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuiltinDefinitionsReturnsEnclosing(t *testing.T) {
	root := fixtureRepo(t)
	idx := buildTestIndex(t, root, IndexOptions{})
	p := NewBuiltin(testParser(t), idx)
	t.Cleanup(func() { _ = p.Close() })

	pack, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot:  root,
		Path:      "compute.go",
		StartLine: 4,
		EndLine:   4,
		Kind:      KindDefinitions,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if pack.Freshness != FreshnessFresh {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessFresh)
	}
	if len(pack.Items) != 1 {
		t.Fatalf("items = %v, want 1 enclosing definition", itemSummary(pack.Items))
	}
	it := pack.Items[0]
	if it.Provider != "builtin" || it.Kind != KindDefinitions {
		t.Errorf("provider=%q kind=%q, want builtin %s", it.Provider, it.Kind, KindDefinitions)
	}
	if it.Path != "compute.go" || it.Symbol != "compute" || it.StartLine != 3 || it.EndLine != 5 {
		t.Errorf("item path=%q symbol=%q %d-%d, want compute.go compute 3-5", it.Path, it.Symbol, it.StartLine, it.EndLine)
	}
	if !strings.Contains(it.Content, "func compute() int {") {
		t.Errorf("content %q does not contain the compute definition", it.Content)
	}
}

func TestBuiltinDefinitionsIncludesRangeDeclaredSymbols(t *testing.T) {
	root := fixtureRepo(t)
	idx := buildTestIndex(t, root, IndexOptions{})
	p := NewBuiltin(testParser(t), idx)
	t.Cleanup(func() { _ = p.Close() })

	pack, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot:  root,
		Path:      "compute.go",
		StartLine: 3,
		EndLine:   9,
		Kind:      KindDefinitions,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	got := map[string]Item{}
	for _, it := range pack.Items {
		got[it.Symbol] = it
	}
	if it, ok := got["compute"]; !ok || it.StartLine != 3 || it.EndLine != 5 {
		t.Errorf("missing compute 3-5 in %v", itemSummary(pack.Items))
	}
	if it, ok := got["localCall"]; !ok || it.StartLine != 7 || it.EndLine != 9 {
		t.Errorf("missing localCall 7-9 in %v", itemSummary(pack.Items))
	}
}

func TestBuiltinCallersReturnsReferenceSites(t *testing.T) {
	root := fixtureRepo(t)
	idx := buildTestIndex(t, root, IndexOptions{})
	p := NewBuiltin(testParser(t), idx)
	t.Cleanup(func() { _ = p.Close() })

	pack, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot: root,
		Symbol:   "compute",
		Kind:     KindCallers,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if pack.Freshness != FreshnessFresh {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessFresh)
	}
	want := []struct {
		path string
		line int
	}{
		{"compute.go", 8},
		{"use_a.rs", 2},
		{"use_b.c", 2},
	}
	if len(pack.Items) != len(want) {
		t.Fatalf("items = %v, want %d caller sites", itemSummary(pack.Items), len(want))
	}
	type site struct {
		path string
		line int
	}
	got := map[site]Item{}
	for _, it := range pack.Items {
		got[site{it.Path, it.StartLine}] = it
		if it.Kind != KindCallers || it.Symbol != "compute" {
			t.Errorf("item %+v: want kind=%s symbol=compute", it, KindCallers)
		}
	}
	for _, w := range want {
		it, ok := got[site{w.path, w.line}]
		if !ok {
			t.Errorf("missing caller %s:%d", w.path, w.line)
			continue
		}
		if it.StartLine != w.line || it.EndLine != w.line {
			t.Errorf("%s: lines %d-%d, want %d", w.path, it.StartLine, it.EndLine, w.line)
		}
	}
}

func TestBuiltinNilIndexIsPartial(t *testing.T) {
	root := fixtureRepo(t)
	p := NewBuiltin(testParser(t), nil)
	t.Cleanup(func() { _ = p.Close() })

	callers, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot: root,
		Symbol:   "compute",
		Kind:     KindCallers,
	})
	if err != nil {
		t.Fatalf("Fetch callers: %v", err)
	}
	if callers.Freshness != FreshnessPartial {
		t.Errorf("callers Freshness = %q, want %q", callers.Freshness, FreshnessPartial)
	}
	if len(callers.Items) != 0 {
		t.Errorf("nil index callers items = %v, want empty pack", itemSummary(callers.Items))
	}

	defs, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot:  root,
		Path:      "compute.go",
		StartLine: 4,
		EndLine:   4,
		Kind:      KindDefinitions,
	})
	if err != nil {
		t.Fatalf("Fetch definitions: %v", err)
	}
	if defs.Freshness != FreshnessPartial {
		t.Errorf("definitions Freshness = %q, want %q (index nil, file-local only)", defs.Freshness, FreshnessPartial)
	}
	if len(defs.Items) != 1 || defs.Items[0].Symbol != "compute" {
		t.Errorf("nil-index definitions = %v, want enclosing compute from the file", itemSummary(defs.Items))
	}
}

func TestBuiltinDoesNotServeTestsOrAPIContract(t *testing.T) {
	root := fixtureRepo(t)
	idx := buildTestIndex(t, root, IndexOptions{})
	p := NewBuiltin(testParser(t), idx)
	t.Cleanup(func() { _ = p.Close() })

	for _, kind := range []Kind{KindTests, KindAPIContract, Kind("not_a_real_kind")} {
		pack, err := p.Fetch(gocontext.Background(), Request{RepoRoot: root, Kind: kind})
		if err != nil {
			t.Fatalf("Fetch %s: %v", kind, err)
		}
		if pack.Freshness != FreshnessPartial {
			t.Errorf("%s Freshness = %q, want %q", kind, pack.Freshness, FreshnessPartial)
		}
		if len(pack.Items) != 0 {
			t.Errorf("%s items = %v, want empty", kind, itemSummary(pack.Items))
		}
		if !notesContain(pack.Notes, string(kind)) {
			t.Errorf("%s notes = %v, want a note that builtin does not serve that kind", kind, pack.Notes)
		}
	}
}

func TestBuiltinStaleWhenIndexedFileChanges(t *testing.T) {
	root := fixtureRepo(t)
	idx := buildTestIndex(t, root, IndexOptions{})
	p := NewBuiltin(testParser(t), idx)
	t.Cleanup(func() { _ = p.Close() })

	target := filepath.Join(root, "compute.go")
	newer := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(target, newer, newer); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	pack, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot: root,
		Symbol:   "compute",
		Kind:     KindCallers,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if pack.Freshness != FreshnessStale {
		t.Errorf("Freshness = %q, want %q after the indexed file changed on disk", pack.Freshness, FreshnessStale)
	}
}

func TestBuiltinImpact(t *testing.T) {
	root := fixtureRepo(t)
	idx := buildTestIndex(t, root, IndexOptions{})
	p := NewBuiltin(testParser(t), idx)
	t.Cleanup(func() { _ = p.Close() })

	pack, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot: root,
		Symbol:   "compute",
		Kind:     KindImpact,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	want := []struct {
		path string
		line int
		text string
	}{
		{"compute.go", 8, "\treturn compute()"},
		{"use_a.rs", 2, "\tlet _ = compute();"},
		{"use_b.c", 2, "\treturn compute();"},
		{"use_a.rs", 6, "\tuse_a();"},
	}
	if len(pack.Items) != len(want) {
		t.Fatalf("items = %v, want %d impact sites", itemSummary(pack.Items), len(want))
	}
	type site struct {
		path string
		line int
	}
	got := map[site]Item{}
	for _, it := range pack.Items {
		got[site{it.Path, it.StartLine}] = it
		if it.Kind != KindImpact {
			t.Errorf("item %+v: want kind=%s", it, KindImpact)
		}
		if it.Symbol != "compute" {
			t.Errorf("item %+v: want symbol=compute", it)
		}
	}
	for _, w := range want {
		it, ok := got[site{w.path, w.line}]
		if !ok {
			t.Errorf("missing impact %s:%d", w.path, w.line)
			continue
		}
		if it.StartLine != w.line || it.EndLine != w.line {
			t.Errorf("%s: lines %d-%d, want %d", w.path, it.StartLine, it.EndLine, w.line)
		}
		if it.Content != w.text {
			t.Errorf("%s:%d Content = %q, want %q", w.path, w.line, it.Content, w.text)
		}
	}
}

func TestBuiltinDefinitionsRefusesSymlinkOutOfRoot(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.go")
	secret := "package secret\n\nfunc leaked() int { return 42 }\n"
	if err := os.WriteFile(outsideFile, []byte(secret), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	root := writeRepo(t, map[string]string{"compute.go": fileComputeGo})
	link := filepath.Join(root, "link.go")
	if err := os.Symlink(outsideFile, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	idx := buildTestIndex(t, root, IndexOptions{})
	p := NewBuiltin(testParser(t), idx)
	t.Cleanup(func() { _ = p.Close() })

	pack, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot:  root,
		Path:      "link.go",
		StartLine: 1,
		EndLine:   10,
		Kind:      KindDefinitions,
	})
	if err == nil {
		t.Fatal("Fetch on symlink: err = nil, want error")
	}
	if strings.Contains(err.Error(), "leaked") || strings.Contains(err.Error(), "return 42") {
		t.Errorf("error leaked outside file content: %v", err)
	}
	if strings.Contains(packToString(pack), "leaked") || strings.Contains(packToString(pack), "return 42") {
		t.Errorf("pack leaked outside file content: %+v", pack)
	}
}

func packToString(p Pack) string {
	var b strings.Builder
	for _, it := range p.Items {
		b.WriteString(it.Path)
		b.WriteString(it.Symbol)
		b.WriteString(it.Content)
	}
	for _, n := range p.Notes {
		b.WriteString(n)
	}
	return b.String()
}

func TestMultiConcatenatesAndTakesWorstFreshness(t *testing.T) {
	a := &stubProvider{name: "a", pack: Pack{
		Items:     []Item{{Provider: "a", Path: "a.go", Content: "A"}},
		Freshness: FreshnessFresh,
		Providers: []string{"a"},
	}}
	b := &stubProvider{name: "b", pack: Pack{
		Items:     []Item{{Provider: "b", Path: "b.go", Content: "B"}},
		Freshness: FreshnessStale,
		Providers: []string{"b"},
	}}
	m := Multi(a, b)
	t.Cleanup(func() { _ = m.Close() })

	pack, err := m.Fetch(gocontext.Background(), Request{})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(pack.Items) != 2 || pack.Items[0].Path != "a.go" || pack.Items[1].Path != "b.go" {
		t.Errorf("items = %v, want a.go then b.go", itemSummary(pack.Items))
	}
	if pack.Freshness != FreshnessStale {
		t.Errorf("Freshness = %q, want stale (worst of fresh and stale)", pack.Freshness)
	}
}

func TestMultiRecordsProviderErrorAndSucceeds(t *testing.T) {
	ok := &stubProvider{name: "ok", pack: Pack{
		Items:     []Item{{Provider: "ok", Path: "ok.go", Content: "ok"}},
		Freshness: FreshnessFresh,
		Providers: []string{"ok"},
	}}
	bad := &stubProvider{name: "bad", err: errors.New("boom")}
	m := Multi(ok, bad)

	pack, err := m.Fetch(gocontext.Background(), Request{})
	if err != nil {
		t.Fatalf("Fetch: %v (one provider succeeded)", err)
	}
	if len(pack.Items) != 1 || pack.Items[0].Path != "ok.go" {
		t.Errorf("items = %v, want ok.go", itemSummary(pack.Items))
	}
	if !notesContain(pack.Notes, "boom") {
		t.Errorf("Notes = %v, want the failed provider error", pack.Notes)
	}
}

func TestMultiAllProvidersFail(t *testing.T) {
	a := &stubProvider{name: "a", err: errors.New("a-fail")}
	b := &stubProvider{name: "b", err: errors.New("b-fail")}
	m := Multi(a, b)

	_, err := m.Fetch(gocontext.Background(), Request{})
	if err == nil {
		t.Fatal("Fetch err = nil, want error when every provider failed")
	}
	if !strings.Contains(err.Error(), "2") {
		t.Errorf("error %q does not mention that 2 providers failed", err)
	}
	if !errors.Is(err, b.err) && !strings.Contains(err.Error(), "b-fail") {
		t.Errorf("error %q does not wrap the last failure", err)
	}
}

func TestMultiCloseClosesAllAndReturnsFirstError(t *testing.T) {
	a := &stubProvider{name: "a", closeErr: errors.New("close-a")}
	b := &stubProvider{name: "b", closeErr: errors.New("close-b")}
	m := Multi(a, b)
	err := m.Close()
	if !a.closed || !b.closed {
		t.Errorf("closed a=%v b=%v, want both closed", a.closed, b.closed)
	}
	if err == nil || !strings.Contains(err.Error(), "close-a") {
		t.Errorf("Close() = %v, want first error close-a (and still close b)", err)
	}
}

type stubProvider struct {
	name     string
	pack     Pack
	err      error
	closed   bool
	closeErr error
}

func (s *stubProvider) Name() string { return s.name }

func (s *stubProvider) Fetch(gocontext.Context, Request) (Pack, error) {
	return s.pack, s.err
}

func (s *stubProvider) Close() error {
	s.closed = true
	return s.closeErr
}

func itemSummary(items []Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Path + ":" + it.Symbol
	}
	return out
}

func notesContain(notes []string, needle string) bool {
	for _, n := range notes {
		if strings.Contains(n, needle) {
			return true
		}
	}
	return false
}
