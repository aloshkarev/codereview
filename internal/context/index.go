package context

import (
	gocontext "context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/vcs/gitdiff"
)

const (
	defaultMaxFileBytes int64 = 1 << 20
	defaultMaxFiles           = 5000
	generatedHeadBytes        = 1024

	// maxBlastRadius caps BlastRadius so a hub symbol cannot emit thousands
	// of sites into a review pack. 256 is enough for an architectural pass
	// to see fan-in; exceeding it is itself a signal and must not flood a
	// small model's context window.
	maxBlastRadius = 256
)

type IndexOptions struct {
	MaxFiles     int
	MaxFileBytes int64
	Languages    []model.Language
}

type Reference struct {
	Path string
	Line int
	Text string
}

type lineKey struct {
	path string
	line int
}

type Index struct {
	Diagnostics []string

	defs      map[string][]lang.Symbol
	refs      map[string][]Reference
	enclosing map[lineKey]string
	mtimes    map[string]time.Time
	root      string
}

type fileJob struct {
	abs  string
	rel  string
	lang model.Language
	info os.FileInfo
}

type fileResult struct {
	rel       string
	defs      []lang.Symbol
	refs      []namedRef
	enclosing map[int]string
	mtime     time.Time
	diag      string
}

type namedRef struct {
	name string
	ref  Reference
}

func BuildIndex(ctx gocontext.Context, repoRoot string, p *lang.Parser, opts IndexOptions) (*Index, error) {
	if p == nil {
		return nil, fmt.Errorf("build index: parser is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("build index: %w", err)
	}
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("build index: resolve root: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("build index: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("build index: %s is not a directory", root)
	}
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = defaultMaxFileBytes
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = defaultMaxFiles
	}

	jobs, diags, err := collectFiles(ctx, root, p, opts)
	if err != nil {
		return nil, fmt.Errorf("build index: %w", err)
	}
	results, err := runJobs(ctx, p, jobs)
	if err != nil {
		return nil, fmt.Errorf("build index: %w", err)
	}
	idx := mergeIndex(root, diags, results)
	return idx, nil
}

// EnclosingName is the innermost indexed symbol covering path:line.
// Empty when the index is nil or the line has no enclosing definition.
func (i *Index) EnclosingName(path string, line int) string {
	if i == nil || path == "" || line < 1 {
		return ""
	}
	return i.enclosing[lineKey{path: path, line: line}]
}

func collectFiles(ctx gocontext.Context, root string, p *lang.Parser, opts IndexOptions) ([]fileJob, []string, error) {
	var jobs []fileJob
	var diags []string
	maxFilesNoted := false
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			diags = append(diags, fmt.Sprintf("skip %s: %v", displayPath(root, path), walkErr))
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return fmt.Errorf("relative path: %w", relErr)
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" || (relSlash != "." && gitdiff.IsVendored(relSlash)) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if gitdiff.IsVendored(relSlash) {
			return nil
		}
		language := model.DetectLanguage(path)
		if !p.Supported(language) || !languageAllowed(language, opts.Languages) {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			diags = append(diags, fmt.Sprintf("skip %s: %v", relSlash, statErr))
			return nil
		}
		if info.Size() > opts.MaxFileBytes {
			diags = append(diags, fmt.Sprintf("skip %s: size %d exceeds MaxFileBytes %d", relSlash, info.Size(), opts.MaxFileBytes))
			return nil
		}
		head, headErr := readHead(path, generatedHeadBytes)
		if headErr != nil {
			diags = append(diags, fmt.Sprintf("skip %s: %v", relSlash, headErr))
			return nil
		}
		if gitdiff.IsGenerated(relSlash, head) {
			return nil
		}
		if len(jobs) >= opts.MaxFiles {
			if !maxFilesNoted {
				diags = append(diags, fmt.Sprintf("MaxFiles %d reached; further supported files were skipped (first skipped: %s)", opts.MaxFiles, relSlash))
				maxFilesNoted = true
			}
			return nil
		}
		jobs = append(jobs, fileJob{abs: path, rel: relSlash, lang: language, info: info})
		return nil
	})
	if err != nil {
		return nil, diags, err
	}
	return jobs, diags, nil
}

func languageAllowed(l model.Language, allow []model.Language) bool {
	if len(allow) == 0 {
		return true
	}
	return slices.Contains(allow, l)
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	got, readErr := f.Read(buf)
	closeErr := f.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return buf[:got], nil
}

func runJobs(ctx gocontext.Context, p *lang.Parser, jobs []fileJob) ([]fileResult, error) {
	if len(jobs) == 0 {
		return nil, ctx.Err()
	}
	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}
	jobsCh := make(chan fileJob)
	outCh := make(chan fileResult)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobsCh {
				if ctx.Err() != nil {
					return
				}
				outCh <- indexFile(p, job)
			}
		}()
	}
	go func() {
		defer close(jobsCh)
		for _, job := range jobs {
			select {
			case <-ctx.Done():
				return
			case jobsCh <- job:
			}
		}
	}()
	go func() {
		wg.Wait()
		close(outCh)
	}()
	var results []fileResult
	for r := range outCh {
		results = append(results, r)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

func indexFile(p *lang.Parser, job fileJob) fileResult {
	out := fileResult{rel: job.rel, mtime: job.info.ModTime(), enclosing: map[int]string{}}
	src, err := os.ReadFile(job.abs)
	if err != nil {
		out.diag = fmt.Sprintf("skip %s: %v", job.rel, err)
		return out
	}
	defs, err := p.Definitions(job.lang, job.rel, src)
	if err != nil {
		out.diag = fmt.Sprintf("skip %s: %v", job.rel, err)
		return out
	}
	out.defs = defs
	defNameLine := make(map[string]map[int]struct{}, len(defs))
	for _, d := range defs {
		line := d.NameLine
		if line == 0 {
			line = d.StartLine
		}
		lines, ok := defNameLine[d.Name]
		if !ok {
			lines = make(map[int]struct{})
			defNameLine[d.Name] = lines
		}
		lines[line] = struct{}{}
	}

	raw := strings.Split(string(src), "\n")
	for i, line := range raw {
		if i == len(raw)-1 && line == "" {
			continue
		}
		lineNo := i + 1
		if name, ok := innermostName(defs, lineNo); ok {
			out.enclosing[lineNo] = name
		}
	}

	occs, err := p.IdentifierOccurrences(job.lang, src)
	if err != nil {
		// Drop any partial result: a failed identifier scan is treated
		// as "skip this file", not as a truncated index.
		return fileResult{rel: job.rel, diag: fmt.Sprintf("skip %s: %v", job.rel, err)}
	}
	type nameLine struct {
		name string
		line int
	}
	seen := make(map[nameLine]struct{})
	for _, occ := range occs {
		if occ.Name == "" || occ.Line < 1 {
			continue
		}
		if lines, ok := defNameLine[occ.Name]; ok {
			if _, isDef := lines[occ.Line]; isDef {
				continue
			}
		}
		k := nameLine{name: occ.Name, line: occ.Line}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		idx := occ.Line - 1
		if idx >= len(raw) {
			continue
		}
		text := strings.TrimRight(raw[idx], "\r")
		out.refs = append(out.refs, namedRef{
			name: occ.Name,
			ref:  Reference{Path: job.rel, Line: occ.Line, Text: text},
		})
	}
	return out
}

func innermostName(defs []lang.Symbol, line int) (string, bool) {
	var best lang.Symbol
	found := false
	for _, s := range defs {
		if line < s.StartLine || line > s.EndLine {
			continue
		}
		if !found || innerSymbol(s, best) {
			best = s
			found = true
		}
	}
	return best.Name, found
}

func innerSymbol(a, b lang.Symbol) bool {
	spanA := a.EndLine - a.StartLine
	spanB := b.EndLine - b.StartLine
	if spanA != spanB {
		return spanA < spanB
	}
	if a.StartLine != b.StartLine {
		return a.StartLine > b.StartLine
	}
	return a.EndLine < b.EndLine
}

func mergeIndex(root string, diags []string, results []fileResult) *Index {
	idx := &Index{
		Diagnostics: append([]string(nil), diags...),
		defs:        make(map[string][]lang.Symbol),
		refs:        make(map[string][]Reference),
		enclosing:   make(map[lineKey]string),
		mtimes:      make(map[string]time.Time),
		root:        root,
	}
	for _, r := range results {
		if r.diag != "" {
			idx.Diagnostics = append(idx.Diagnostics, r.diag)
			if len(r.defs) == 0 && len(r.refs) == 0 {
				continue
			}
		}
		idx.mtimes[r.rel] = r.mtime
		for _, d := range r.defs {
			idx.defs[d.Name] = append(idx.defs[d.Name], d)
		}
		for _, nr := range r.refs {
			idx.refs[nr.name] = append(idx.refs[nr.name], nr.ref)
		}
		for line, name := range r.enclosing {
			idx.enclosing[lineKey{path: r.rel, line: line}] = name
		}
	}
	for name := range idx.defs {
		slices.SortFunc(idx.defs[name], func(a, b lang.Symbol) int {
			if a.Path != b.Path {
				return strings.Compare(a.Path, b.Path)
			}
			return a.StartLine - b.StartLine
		})
	}
	for name := range idx.refs {
		slices.SortFunc(idx.refs[name], func(a, b Reference) int {
			if a.Path != b.Path {
				return strings.Compare(a.Path, b.Path)
			}
			return a.Line - b.Line
		})
	}
	slices.Sort(idx.Diagnostics)
	return idx
}

func (i *Index) DefinitionsOf(symbol string) []lang.Symbol {
	if i == nil {
		return nil
	}
	src := i.defs[symbol]
	out := make([]lang.Symbol, len(src))
	copy(out, src)
	return out
}

func (i *Index) ReferencesTo(symbol string) []Reference {
	if i == nil {
		return nil
	}
	src := i.refs[symbol]
	out := make([]Reference, len(src))
	copy(out, src)
	return out
}

func (i *Index) BlastRadius(symbols []string, maxDepth int) []Reference {
	if i == nil || maxDepth < 1 {
		return nil
	}
	seen := make(map[lineKey]struct{})
	var out []Reference
	frontier := append([]string(nil), symbols...)
	for depth := 1; depth <= maxDepth; depth++ {
		next := make([]string, 0)
		nextSeen := make(map[string]struct{})
		for _, sym := range frontier {
			for _, ref := range i.refs[sym] {
				k := lineKey{path: ref.Path, line: ref.Line}
				if _, ok := seen[k]; ok {
					continue
				}
				if len(out) >= maxBlastRadius {
					return out
				}
				seen[k] = struct{}{}
				out = append(out, ref)
				if name, ok := i.enclosing[k]; ok && name != "" {
					if _, dup := nextSeen[name]; !dup {
						nextSeen[name] = struct{}{}
						next = append(next, name)
					}
				}
			}
		}
		frontier = next
	}
	return out
}

func (i *Index) fileStale(rel string) bool {
	if i == nil || rel == "" {
		return false
	}
	indexed, ok := i.mtimes[rel]
	if !ok {
		return false
	}
	abs := filepath.Join(i.root, filepath.FromSlash(rel))
	info, err := os.Stat(abs)
	if err != nil {
		return true
	}
	return info.ModTime().After(indexed)
}

// Freshness reports the worst label for the given relative paths.
// Unindexed paths are unknown. Non-empty Diagnostics make the index
// at least partial: a truncated walk must not look fresh.
func (i *Index) Freshness(paths []string) Freshness {
	if i == nil {
		return FreshnessUnknown
	}
	worst := FreshnessFresh
	if len(i.Diagnostics) > 0 {
		worst = FreshnessPartial
	}
	considered, missing := 0, 0
	for _, p := range paths {
		if p == "" {
			continue
		}
		considered++
		if _, ok := i.mtimes[p]; !ok {
			missing++
			continue
		}
		if i.fileStale(p) {
			worst = WorseFreshness(worst, FreshnessStale)
		}
	}
	if considered > 0 && missing == considered {
		return WorseFreshness(worst, FreshnessUnknown)
	}
	if missing > 0 {
		worst = WorseFreshness(worst, FreshnessUnknown)
	}
	return worst
}

func displayPath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}
