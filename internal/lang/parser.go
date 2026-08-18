package lang

import (
	"fmt"
	"sync"

	ts "github.com/tree-sitter/go-tree-sitter"
	tsc "github.com/tree-sitter/tree-sitter-c/bindings/go"
	tscpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"
	tsgo "github.com/tree-sitter/tree-sitter-go/bindings/go"
	tspy "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tsrust "github.com/tree-sitter/tree-sitter-rust/bindings/go"

	"gitlab.local/tools/codereview/internal/model"
)

type langState struct {
	language *ts.Language
	query    *ts.Query
	idle     []*ts.Parser
}

// Parser extracts definitions and identifiers using tree-sitter.
//
// It is safe for concurrent use: Definitions, EnclosingDefinition,
// ReferencedIdentifiers, IdentifierOccurrences and SourceTokens may run in parallel
// across goroutines. Each call
// borrows its own ts.Parser from a per-language free-list (an idle slice
// guarded by mu) so workers do not serialize on a single Parse. Cached
// *ts.Language values are shared: the C API takes const TSLanguage* and
// native grammars are immutable static tables (ts_language_copy is a
// pointer return except for WASM). Compiled queries are shared; each call
// allocates its own QueryCursor. mu guards only cache population, the
// free-list, and Close. Close is idempotent, waits for in-flight calls,
// then closes every idle parser and query. After Close, parse methods
// return an error.
type Parser struct {
	mu       sync.Mutex
	closed   bool
	langs    map[model.Language]*langState
	inFlight sync.WaitGroup
}

func NewParser() *Parser {
	return &Parser{langs: make(map[model.Language]*langState)}
}

// Close releases every cached query and idle tree-sitter Parser. It is
// safe to call more than once. In-flight methods finish against live
// parsers and queries; Close waits for them, and a parser returned after
// Close is closed instead of being put back on the free-list.
func (p *Parser) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	p.inFlight.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, st := range p.langs {
		if st.query != nil {
			st.query.Close()
		}
		for i, parser := range st.idle {
			if parser != nil {
				parser.Close()
			}
			st.idle[i] = nil
		}
		st.idle = nil
	}
	p.langs = nil
}

func (p *Parser) Supported(lang model.Language) bool {
	_, ok := querySource(lang)
	return ok
}

func unsupported(lang model.Language) error {
	return fmt.Errorf("unsupported language %q", lang)
}

func (p *Parser) state(lang model.Language) (*langState, error) {
	if st, ok := p.langs[lang]; ok {
		return st, nil
	}
	src, ok := querySource(lang)
	if !ok {
		return nil, unsupported(lang)
	}
	tsLang, err := newTSLanguage(lang)
	if err != nil {
		return nil, err
	}
	query, qerr := ts.NewQuery(tsLang, src)
	if qerr != nil {
		return nil, fmt.Errorf("compile %s query: %w", lang, qerr)
	}
	st := &langState{language: tsLang, query: query}
	p.langs[lang] = st
	return st, nil
}

func newTSLanguage(lang model.Language) (*ts.Language, error) {
	var ptr *ts.Language
	switch lang {
	case model.LangC:
		ptr = ts.NewLanguage(tsc.Language())
	case model.LangCPP:
		ptr = ts.NewLanguage(tscpp.Language())
	case model.LangRust:
		ptr = ts.NewLanguage(tsrust.Language())
	case model.LangGo:
		ptr = ts.NewLanguage(tsgo.Language())
	case model.LangPython:
		ptr = ts.NewLanguage(tspy.Language())
	default:
		return nil, unsupported(lang)
	}
	if ptr == nil {
		return nil, fmt.Errorf("tree-sitter language %q is nil", lang)
	}
	return ptr, nil
}

// acquire borrows a parser for lang. The caller must Close the Tree
// derived from it before release; returning a parser while its Tree is
// still in use is forbidden.
func (p *Parser) acquire(lang model.Language) (*langState, *ts.Parser, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, nil, fmt.Errorf("parser is closed")
	}
	st, err := p.state(lang)
	if err != nil {
		p.mu.Unlock()
		return nil, nil, err
	}
	var parser *ts.Parser
	if n := len(st.idle); n > 0 {
		parser = st.idle[n-1]
		st.idle[n-1] = nil
		st.idle = st.idle[:n-1]
	}
	tsLang := st.language
	p.inFlight.Add(1)
	p.mu.Unlock()

	if parser != nil {
		return st, parser, nil
	}
	parser = ts.NewParser()
	if err := parser.SetLanguage(tsLang); err != nil {
		parser.Close()
		p.inFlight.Done()
		return nil, nil, fmt.Errorf("set language %s: %w", lang, err)
	}
	return st, parser, nil
}

func (p *Parser) release(st *langState, parser *ts.Parser) {
	if parser == nil {
		return
	}
	p.mu.Lock()
	closed := p.closed
	if !closed && st != nil {
		st.idle = append(st.idle, parser)
		parser = nil
	}
	p.mu.Unlock()
	if parser != nil {
		parser.Close()
	}
	p.inFlight.Done()
}

func (p *Parser) parse(lang model.Language, src []byte) (*ts.Tree, *langState, *ts.Parser, error) {
	st, parser, err := p.acquire(lang)
	if err != nil {
		return nil, nil, nil, err
	}
	// owned stays false until the caller takes the parser. The defer
	// therefore releases on a panic from Parse and on the nil-tree path,
	// and does not double-release after a successful return.
	owned := false
	defer func() {
		if !owned {
			p.release(st, parser)
		}
	}()
	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil, nil, nil, fmt.Errorf("parse %s: tree-sitter returned nil tree", lang)
	}
	owned = true
	return tree, st, parser, nil
}

// withTree parses src and runs fn against the tree. The parser is released
// on every exit from fn, including a panic.
func (p *Parser) withTree(lang model.Language, src []byte, fn func(*ts.Tree, *langState) error) error {
	tree, st, parser, err := p.parse(lang, src)
	if err != nil {
		return err
	}
	// Order is load-bearing: register the parser release first and the
	// tree close second so LIFO closes the tree before its parser is
	// returned to the free-list. Reordering these two lines would return
	// a parser while a tree derived from it is still alive.
	defer p.release(st, parser)
	defer tree.Close()
	return fn(tree, st)
}
