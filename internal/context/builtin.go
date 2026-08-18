package context

import (
	gocontext "context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/model"
)

const builtinName = "builtin"

type builtin struct {
	parser *lang.Parser
	idx    *Index
}

func NewBuiltin(p *lang.Parser, idx *Index) Provider {
	return &builtin{parser: p, idx: idx}
}

func (b *builtin) Name() string { return builtinName }

func (b *builtin) Close() error { return nil }

func (b *builtin) Fetch(ctx gocontext.Context, req Request) (Pack, error) {
	if err := ctx.Err(); err != nil {
		return Pack{}, fmt.Errorf("fetch builtin: %w", err)
	}
	if b.parser == nil {
		return Pack{}, fmt.Errorf("fetch builtin: parser is nil")
	}
	switch req.Kind {
	case KindTests, KindAPIContract:
		return b.unserved(req.Kind), nil
	case KindDefinitions:
		return b.fetchDefinitions(req)
	case KindCallers:
		return b.fetchCallers(req, false)
	case KindImpact:
		return b.fetchCallers(req, true)
	default:
		return b.unserved(req.Kind), nil
	}
}

func (b *builtin) unserved(kind Kind) Pack {
	return Pack{
		Freshness: FreshnessPartial,
		Providers: []string{builtinName},
		Notes:     []string{fmt.Sprintf("builtin provider does not serve kind %q", kind)},
	}
}

func (b *builtin) fetchDefinitions(req Request) (Pack, error) {
	src, _, err := b.readFile(req)
	if err != nil {
		return Pack{}, err
	}
	language := model.DetectLanguage(req.Path)
	end := req.EndLine
	if end < req.StartLine {
		end = req.StartLine
	}
	var items []Item
	seen := map[string]struct{}{}
	encl, ok, err := b.parser.EnclosingDefinition(language, req.Path, src, req.StartLine)
	if err != nil {
		return Pack{}, fmt.Errorf("enclosing definition %s: %w", req.Path, err)
	}
	if ok {
		items = append(items, defItem(req.Path, encl, src))
		seen[defKey(encl)] = struct{}{}
	}
	defs, err := b.parser.Definitions(language, req.Path, src)
	if err != nil {
		return Pack{}, fmt.Errorf("definitions %s: %w", req.Path, err)
	}
	for _, d := range defs {
		if d.StartLine < req.StartLine || d.StartLine > end {
			continue
		}
		key := defKey(d)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		items = append(items, defItem(req.Path, d, src))
	}
	items, tokens := PackItems(items, req.BudgetTokens)
	return Pack{
		Items:           items,
		Freshness:       b.definitionsFreshness(),
		Providers:       []string{builtinName},
		TokensEstimated: tokens,
	}, nil
}

func (b *builtin) fetchCallers(req Request, impact bool) (Pack, error) {
	if b.idx == nil {
		return Pack{
			Freshness: FreshnessPartial,
			Providers: []string{builtinName},
			Notes:     []string{"builtin provider has no repository index; callers are unavailable"},
		}, nil
	}
	symbol := req.Symbol
	if symbol == "" {
		var err error
		symbol, err = b.enclosingName(req)
		if err != nil {
			return Pack{}, err
		}
	}
	var refs []Reference
	if impact {
		refs = b.idx.BlastRadius([]string{symbol}, 2)
	} else {
		refs = b.idx.ReferencesTo(symbol)
	}
	items := make([]Item, 0, len(refs))
	kind := KindCallers
	if impact {
		kind = KindImpact
	}
	for _, r := range refs {
		items = append(items, Item{
			Provider:  builtinName,
			Kind:      kind,
			Path:      r.Path,
			StartLine: r.Line,
			EndLine:   r.Line,
			Symbol:    symbol,
			Content:   r.Text,
		})
	}
	items, tokens := PackItems(items, req.BudgetTokens)
	return Pack{
		Items:           items,
		Freshness:       b.refsFreshness(req, refs),
		Providers:       []string{builtinName},
		TokensEstimated: tokens,
	}, nil
}

func (b *builtin) enclosingName(req Request) (string, error) {
	src, _, err := b.readFile(req)
	if err != nil {
		return "", err
	}
	language := model.DetectLanguage(req.Path)
	encl, ok, err := b.parser.EnclosingDefinition(language, req.Path, src, req.StartLine)
	if err != nil {
		return "", fmt.Errorf("enclosing definition %s: %w", req.Path, err)
	}
	if !ok {
		return "", nil
	}
	return encl.Name, nil
}

func (b *builtin) readFile(req Request) ([]byte, string, error) {
	root, err := filepath.Abs(req.RepoRoot)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, err)
	}
	abs := filepath.Join(root, filepath.FromSlash(req.Path))
	if err := pathInsideRoot(root, abs); err != nil {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, err)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, fmt.Errorf("symbolic link"))
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, err)
	}
	resolvedAbs, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, err)
	}
	if err := pathInsideRoot(resolvedRoot, resolvedAbs); err != nil {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, err)
	}
	src, err := os.ReadFile(abs)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", req.Path, err)
	}
	return src, abs, nil
}

func pathInsideRoot(root, abs string) error {
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("path escapes repository root")
	}
	return nil
}

func (b *builtin) definitionsFreshness() Freshness {
	if b.idx == nil {
		return FreshnessPartial
	}
	return FreshnessFresh
}

func (b *builtin) refsFreshness(req Request, refs []Reference) Freshness {
	if b.idx == nil {
		return FreshnessPartial
	}
	if b.idx.fileStale(req.Path) {
		return FreshnessStale
	}
	seen := map[string]struct{}{}
	for _, r := range refs {
		if _, ok := seen[r.Path]; ok {
			continue
		}
		seen[r.Path] = struct{}{}
		if b.idx.fileStale(r.Path) {
			return FreshnessStale
		}
	}
	return FreshnessFresh
}

func defKey(s lang.Symbol) string {
	return fmt.Sprintf("%s:%d", s.Name, s.StartLine)
}

func defItem(path string, s lang.Symbol, src []byte) Item {
	return Item{
		Provider:  builtinName,
		Kind:      KindDefinitions,
		Path:      path,
		StartLine: s.StartLine,
		EndLine:   s.EndLine,
		Symbol:    s.Name,
		Content:   snippet(src, s.StartLine, s.EndLine),
	}
}

func snippet(src []byte, start, end int) string {
	lines := strings.Split(string(src), "\n")
	if start < 1 {
		start = 1
	}
	if end < start {
		end = start
	}
	if start > len(lines) {
		return ""
	}
	if end > len(lines) {
		end = len(lines)
	}
	return strings.Join(lines[start-1:end], "\n")
}
