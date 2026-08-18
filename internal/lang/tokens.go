package lang

import (
	"slices"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"gitlab.local/tools/codereview/internal/model"
)

// SourceTokens is one parse of source with comments and string literals
// excluded from the token stream. Line numbers on identifiers are 1-based
// within src, not within a surrounding file.
type SourceTokens struct {
	Identifiers   []IdentifierOccurrence
	Kinds         []string
	FieldTags     []string
	Decorators    []string
	FuncNames     []string
	TypeNames     []string
	CodeView      string
	ExceptPass    bool
	CatchEmpty    bool
	NonStaticFunc bool
	HasPub        bool
}

func (t SourceTokens) HasKind(kind string) bool {
	_, ok := slices.BinarySearch(t.Kinds, kind)
	return ok
}

func (t SourceTokens) HasIdent(name string) bool {
	for _, o := range t.Identifiers {
		if o.Name == name {
			return true
		}
	}
	return false
}

func (t SourceTokens) HasAnyIdent(names ...string) bool {
	if len(names) == 0 || len(t.Identifiers) == 0 {
		return false
	}
	want := make(map[string]struct{}, len(names))
	for _, n := range names {
		want[n] = struct{}{}
	}
	for _, o := range t.Identifiers {
		if _, ok := want[o.Name]; ok {
			return true
		}
	}
	return false
}

// SourceTokens parses src once. Comments and string literals are blanked
// in CodeView and omitted from Identifiers. Unsupported languages return
// an error; tree-sitter ERROR nodes still yield whatever tokens the
// grammar recovered.
func (p *Parser) SourceTokens(lang model.Language, src []byte) (SourceTokens, error) {
	if !p.Supported(lang) {
		return SourceTokens{}, unsupported(lang)
	}
	var out SourceTokens
	err := p.withTree(lang, src, func(tree *ts.Tree, _ *langState) error {
		out = collectSourceTokens(tree.RootNode(), src, keywordSet(lang))
		return nil
	})
	return out, err
}

type tokenAccum struct {
	idents     []IdentifierOccurrence
	kindSet    map[string]struct{}
	fieldTags  []string
	decorators []string
	funcNames  []string
	typeNames  []string
	code       []byte
	exceptPass bool
	catchEmpty bool
	nonStatic  bool
	hasPub     bool
	src        []byte
	kw         map[string]struct{}
}

func collectSourceTokens(root *ts.Node, src []byte, kw map[string]struct{}) SourceTokens {
	acc := tokenAccum{
		kindSet: make(map[string]struct{}),
		code:    slices.Clone(src),
		src:     src,
		kw:      kw,
	}
	walkTokens(root, &acc)
	if !acc.exceptPass && acc.hasKind("except") && !acc.hasKind("except_clause") && acc.hasKind("pass_statement") {
		// Fragment `except: pass` without a surrounding try parses as ERROR
		// but still carries the except keyword and a pass_statement.
		acc.exceptPass = true
	}
	kinds := make([]string, 0, len(acc.kindSet))
	for k := range acc.kindSet {
		kinds = append(kinds, k)
	}
	slices.Sort(kinds)
	return SourceTokens{
		Identifiers:   acc.idents,
		Kinds:         kinds,
		FieldTags:     acc.fieldTags,
		Decorators:    acc.decorators,
		FuncNames:     acc.funcNames,
		TypeNames:     acc.typeNames,
		CodeView:      string(acc.code),
		ExceptPass:    acc.exceptPass,
		CatchEmpty:    acc.catchEmpty,
		NonStaticFunc: acc.nonStatic,
		HasPub:        acc.hasPub,
	}
}

func (a *tokenAccum) hasKind(k string) bool {
	_, ok := a.kindSet[k]
	return ok
}

func walkTokens(n *ts.Node, acc *tokenAccum) {
	if n == nil {
		return
	}
	kind := n.Kind()
	if isNoiseKind(kind) {
		blankBytes(acc.code, n.StartByte(), n.EndByte())
		return
	}
	acc.kindSet[kind] = struct{}{}
	if isIdentKind(kind) {
		text := n.Utf8Text(acc.src)
		if text != "" {
			if _, banned := acc.kw[text]; !banned {
				ns, _ := nodeLines(n)
				acc.idents = append(acc.idents, IdentifierOccurrence{Name: text, Line: ns})
			}
		}
	}
	switch kind {
	case "pass_statement":
		if hasAncestor(n, "except_clause") {
			acc.exceptPass = true
		}
	case "catch_clause":
		if catchBodyEmpty(n) {
			acc.catchEmpty = true
		}
	case "visibility_modifier", "pub":
		acc.hasPub = true
	case "decorator":
		acc.decorators = append(acc.decorators, subtreeIdents(n, acc.src)...)
	case "function_declaration", "method_declaration", "function_item", "function_signature_item":
		if name := nodeFieldName(n, acc.src); name != "" {
			acc.funcNames = append(acc.funcNames, name)
		}
	case "function_definition":
		name := nodeFieldName(n, acc.src)
		if name == "" {
			name = cDeclaratorName(n, acc.src)
		}
		if name != "" {
			acc.funcNames = append(acc.funcNames, name)
		}
		if !hasStaticStorage(n, acc.src) && !inAnonymousNamespace(n, acc.src) {
			acc.nonStatic = true
		}
	case "declaration":
		if functionDeclarator(n) && !hasStaticStorage(n, acc.src) && !inAnonymousNamespace(n, acc.src) {
			acc.nonStatic = true
			if name := cDeclaratorName(n, acc.src); name != "" {
				acc.funcNames = append(acc.funcNames, name)
			}
		}
	case "class_definition", "class_specifier", "struct_specifier", "type_spec", "type_item":
		if name := nodeFieldName(n, acc.src); name != "" {
			acc.typeNames = append(acc.typeNames, name)
		}
	case "field_declaration":
		acc.fieldTags = append(acc.fieldTags, fieldTagLiterals(n, acc.src)...)
	}
	for i := uint(0); i < n.ChildCount(); i++ {
		walkTokens(n.Child(i), acc)
	}
}

func blankBytes(dst []byte, start, end uint) {
	from, to := int(start), int(end)
	if from < 0 {
		from = 0
	}
	if to > len(dst) {
		to = len(dst)
	}
	for i := from; i < to; i++ {
		if dst[i] != '\n' {
			dst[i] = ' '
		}
	}
}

func nodeFieldName(n *ts.Node, src []byte) string {
	if name := n.ChildByFieldName("name"); name != nil {
		text := name.Utf8Text(src)
		if text != "" {
			return text
		}
	}
	return ""
}

func cDeclaratorName(n *ts.Node, src []byte) string {
	decl := n.ChildByFieldName("declarator")
	return unwrapDeclaratorName(decl, src)
}

func unwrapDeclaratorName(n *ts.Node, src []byte) string {
	for n != nil {
		switch n.Kind() {
		case "identifier", "field_identifier", "type_identifier":
			return n.Utf8Text(src)
		case "function_declarator", "pointer_declarator", "reference_declarator", "parenthesized_declarator", "init_declarator":
			n = n.ChildByFieldName("declarator")
		default:
			if inner := n.ChildByFieldName("declarator"); inner != nil {
				n = inner
				continue
			}
			if name := n.ChildByFieldName("name"); name != nil {
				return name.Utf8Text(src)
			}
			return ""
		}
	}
	return ""
}

func hasStaticStorage(n *ts.Node, src []byte) bool {
	for i := uint(0); i < n.ChildCount(); i++ {
		c := n.Child(i)
		switch c.Kind() {
		case "storage_class_specifier":
			if c.Utf8Text(src) == "static" {
				return true
			}
		case "compound_statement", "block", "declaration_list", "function_declarator":
			continue
		}
	}
	return false
}

func inAnonymousNamespace(n *ts.Node, src []byte) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() != "namespace_definition" {
			continue
		}
		name := p.ChildByFieldName("name")
		if name == nil || strings.TrimSpace(name.Utf8Text(src)) == "" {
			return true
		}
	}
	return false
}

func catchBodyEmpty(n *ts.Node) bool {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		switch c.Kind() {
		case "compound_statement", "block":
			return c.NamedChildCount() == 0
		}
	}
	return false
}

func subtreeIdents(n *ts.Node, src []byte) []string {
	var out []string
	var walk func(*ts.Node)
	walk = func(x *ts.Node) {
		if x == nil {
			return
		}
		if isIdentKind(x.Kind()) {
			text := x.Utf8Text(src)
			if text != "" {
				out = append(out, text)
			}
		}
		for i := uint(0); i < x.ChildCount(); i++ {
			walk(x.Child(i))
		}
	}
	walk(n)
	return out
}

func fieldTagLiterals(n *ts.Node, src []byte) []string {
	var out []string
	var walk func(*ts.Node)
	walk = func(x *ts.Node) {
		if x == nil {
			return
		}
		switch x.Kind() {
		case "raw_string_literal", "interpreted_string_literal":
			text := strings.TrimSpace(x.Utf8Text(src))
			if text != "" {
				out = append(out, text)
			}
			return
		}
		for i := uint(0); i < x.ChildCount(); i++ {
			walk(x.Child(i))
		}
	}
	walk(n)
	return out
}
