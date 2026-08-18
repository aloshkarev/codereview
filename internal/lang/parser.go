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
	parser *ts.Parser
	query  *ts.Query
}

// Parser extracts definitions and identifiers using tree-sitter.
//
// It is safe for concurrent use. A single tree-sitter Parser is not safe
// for concurrent Parse calls, so all Parse and query work is serialized by
// mu. One ts.Parser (and compiled query) is cached per language rather
// than allocating a parser per goroutine, which keeps C heap usage bounded
// and matches the required per-language cache.
type Parser struct {
	mu     sync.Mutex
	closed bool
	langs  map[model.Language]*langState
}

func NewParser() *Parser {
	return &Parser{langs: make(map[model.Language]*langState)}
}

// Close releases every cached tree-sitter Parser and Query. It is safe to
// call more than once. Trees and query cursors created by in-flight methods
// are closed by those methods; Close must not race them, which is why mu
// covers the whole parse-and-query critical section.
func (p *Parser) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	for _, st := range p.langs {
		if st.query != nil {
			st.query.Close()
		}
		if st.parser != nil {
			st.parser.Close()
		}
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
	parser := ts.NewParser()
	if err := parser.SetLanguage(tsLang); err != nil {
		parser.Close()
		return nil, fmt.Errorf("set language %s: %w", lang, err)
	}
	query, qerr := ts.NewQuery(tsLang, src)
	if qerr != nil {
		parser.Close()
		return nil, fmt.Errorf("compile %s query: %w", lang, qerr)
	}
	st := &langState{parser: parser, query: query}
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

func (p *Parser) parseLocked(lang model.Language, src []byte) (*ts.Tree, *langState, error) {
	if p.closed {
		return nil, nil, fmt.Errorf("parser is closed")
	}
	st, err := p.state(lang)
	if err != nil {
		return nil, nil, err
	}
	tree := st.parser.Parse(src, nil)
	if tree == nil {
		return nil, nil, fmt.Errorf("parse %s: tree-sitter returned nil tree", lang)
	}
	return tree, st, nil
}
