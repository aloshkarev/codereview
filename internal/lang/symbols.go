package lang

import (
	"slices"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"gitlab.local/tools/codereview/internal/model"
)

func (p *Parser) Definitions(lang model.Language, path string, src []byte) ([]Symbol, error) {
	if !p.Supported(lang) {
		return nil, unsupported(lang)
	}
	var out []Symbol
	err := p.withTree(lang, src, func(tree *ts.Tree, st *langState) error {
		out = extractDefs(st, tree, lang, path, src)
		return nil
	})
	return out, err
}

func (p *Parser) EnclosingDefinition(lang model.Language, path string, src []byte, line int) (Symbol, bool, error) {
	if !p.Supported(lang) {
		return Symbol{}, false, unsupported(lang)
	}
	var best Symbol
	found := false
	err := p.withTree(lang, src, func(tree *ts.Tree, st *langState) error {
		for _, s := range extractDefs(st, tree, lang, path, src) {
			if line < s.StartLine || line > s.EndLine {
				continue
			}
			if !found || inner(s, best) {
				best = s
				found = true
			}
		}
		return nil
	})
	return best, found, err
}

func (p *Parser) ReferencedIdentifiers(lang model.Language, src []byte, startLine, endLine int) ([]string, error) {
	if !p.Supported(lang) {
		return nil, unsupported(lang)
	}
	var out []string
	err := p.withTree(lang, src, func(tree *ts.Tree, st *langState) error {
		kw := keywordSet(lang)
		found := make(map[string]struct{})
		walkIdentifiers(tree.RootNode(), src, startLine, endLine, true, kw, func(name string, _ int) {
			found[name] = struct{}{}
		})
		out = make([]string, 0, len(found))
		for name := range found {
			out = append(out, name)
		}
		slices.Sort(out)
		return nil
	})
	return out, err
}

func (p *Parser) IdentifierOccurrences(lang model.Language, src []byte) ([]IdentifierOccurrence, error) {
	if !p.Supported(lang) {
		return nil, unsupported(lang)
	}
	var out []IdentifierOccurrence
	err := p.withTree(lang, src, func(tree *ts.Tree, _ *langState) error {
		kw := keywordSet(lang)
		walkIdentifiers(tree.RootNode(), src, 0, 0, false, kw, func(name string, line int) {
			out = append(out, IdentifierOccurrence{Name: name, Line: line})
		})
		return nil
	})
	return out, err
}

func inner(a, b Symbol) bool {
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

func extractDefs(st *langState, tree *ts.Tree, lang model.Language, path string, src []byte) []Symbol {
	cursor := ts.NewQueryCursor()
	defer cursor.Close()
	matches := cursor.Matches(st.query, tree.RootNode(), src)
	names := st.query.CaptureNames()
	seen := make(map[uintptr]struct{})
	var out []Symbol
	for match := matches.Next(); match != nil; match = matches.Next() {
		var defNode, nameNode ts.Node
		var recvNode ts.Node
		haveDef, haveName, haveRecv := false, false, false
		for _, cap := range match.Captures {
			if int(cap.Index) >= len(names) {
				continue
			}
			switch names[cap.Index] {
			case "def":
				defNode = cap.Node
				haveDef = true
			case "name":
				nameNode = cap.Node
				haveName = true
			case "receiver":
				recvNode = cap.Node
				haveRecv = true
			}
		}
		if !haveDef || !haveName {
			continue
		}
		if _, ok := seen[defNode.Id()]; ok {
			continue
		}
		if skipDef(&defNode, lang) {
			continue
		}
		span := definitionSpan(defNode)
		name := nameNode.Utf8Text(src)
		recv := ""
		if haveRecv {
			recv = strings.TrimPrefix(recvNode.Utf8Text(src), "*")
		} else if nameNode.Kind() == "qualified_identifier" {
			name, recv = cppQualifiedParts(&nameNode, src)
		} else {
			recv = rustImplReceiver(&defNode, src)
		}
		if name == "" {
			continue
		}
		kind := classify(&defNode, lang)
		if kind == "" {
			continue
		}
		start, end := nodeLines(&span)
		nameLine, _ := nodeLines(&nameNode)
		seen[defNode.Id()] = struct{}{}
		out = append(out, Symbol{
			Name:      name,
			Kind:      kind,
			Path:      path,
			StartLine: start,
			EndLine:   end,
			NameLine:  nameLine,
			Receiver:  recv,
			Signature: firstLineSignature(src, &span),
		})
	}
	slices.SortFunc(out, func(a, b Symbol) int {
		if a.StartLine != b.StartLine {
			return a.StartLine - b.StartLine
		}
		if a.EndLine != b.EndLine {
			return a.EndLine - b.EndLine
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func definitionSpan(def ts.Node) ts.Node {
	if p := def.Parent(); p != nil {
		switch p.Kind() {
		case "decorated_definition", "template_declaration":
			return *p
		}
	}
	return def
}

func skipDef(def *ts.Node, lang model.Language) bool {
	switch def.Kind() {
	case "declaration":
		return hasAncestor(def, "function_definition")
	case "struct_specifier":
		if lang == model.LangC || lang == model.LangCPP {
			return hasAncestor(def, "function_definition")
		}
	}
	return false
}

func classify(def *ts.Node, lang model.Language) SymbolKind {
	switch def.Kind() {
	case "function_declaration":
		return SymbolFunction
	case "method_declaration":
		return SymbolMethod
	case "function_item":
		if hasAncestor(def, "impl_item") {
			return SymbolMethod
		}
		return SymbolFunction
	case "function_signature_item":
		return SymbolMethod
	case "function_definition":
		if lang == model.LangPython {
			if hasAncestor(def, "class_definition") {
				return SymbolMethod
			}
			return SymbolFunction
		}
		if hasAncestor(def, "class_specifier", "struct_specifier") || memberFunctionDeclarator(def) {
			return SymbolMethod
		}
		return SymbolFunction
	case "class_definition", "class_specifier", "struct_specifier", "struct_item", "trait_item", "enum_item", "enum_specifier", "type_spec", "type_item", "type_alias":
		return SymbolType
	case "field_declaration":
		if functionDeclarator(def) {
			return SymbolMethod
		}
		return SymbolField
	case "declaration":
		return SymbolVariable
	case "preproc_def":
		return SymbolMacro
	case "namespace_definition":
		return SymbolNamespace
	default:
		return ""
	}
}

func functionDeclarator(def *ts.Node) bool {
	decl := def.ChildByFieldName("declarator")
	return decl != nil && decl.Kind() == "function_declarator"
}

func memberFunctionDeclarator(def *ts.Node) bool {
	decl := def.ChildByFieldName("declarator")
	if decl == nil || decl.Kind() != "function_declarator" {
		return false
	}
	inner := decl.ChildByFieldName("declarator")
	if inner == nil {
		return false
	}
	switch inner.Kind() {
	case "field_identifier":
		return true
	case "qualified_identifier":
		// C++ syntax cannot tell a namespace qualifier (int ns::free_fn())
		// from a class qualifier (int Class::method()). Both are a
		// qualified_identifier; semantic analysis would be required to
		// distinguish them. Treat every such declarator as a method and
		// keep the qualifier in Receiver so a consumer can see which
		// name was written either way.
		return true
	default:
		return false
	}
}

func cppQualifiedParts(n *ts.Node, src []byte) (name, receiver string) {
	parts := cppQualifiedComponents(n, src)
	if len(parts) == 0 {
		return "", ""
	}
	if len(parts) == 1 {
		return parts[0], ""
	}
	return parts[len(parts)-1], strings.Join(parts[:len(parts)-1], "::")
}

func cppQualifiedComponents(n *ts.Node, src []byte) []string {
	if n == nil {
		return nil
	}
	switch n.Kind() {
	case "qualified_identifier":
		var parts []string
		if scope := n.ChildByFieldName("scope"); scope != nil {
			parts = append(parts, cppQualifiedComponents(scope, src)...)
		}
		if name := n.ChildByFieldName("name"); name != nil {
			parts = append(parts, cppQualifiedComponents(name, src)...)
		}
		return parts
	case "namespace_identifier", "identifier", "type_identifier", "field_identifier":
		text := n.Utf8Text(src)
		if text == "" {
			return nil
		}
		return []string{text}
	default:
		text := n.Utf8Text(src)
		if text == "" {
			return nil
		}
		return []string{text}
	}
}

func rustImplReceiver(def *ts.Node, src []byte) string {
	if def.Kind() != "function_item" {
		return ""
	}
	for p := def.Parent(); p != nil; p = p.Parent() {
		if p.Kind() != "impl_item" {
			continue
		}
		typ := p.ChildByFieldName("type")
		if typ == nil {
			return ""
		}
		return implTypeName(typ, src)
	}
	return ""
}

func implTypeName(n *ts.Node, src []byte) string {
	switch n.Kind() {
	case "type_identifier", "identifier":
		return n.Utf8Text(src)
	case "generic_type":
		if inner := n.ChildByFieldName("type"); inner != nil {
			return implTypeName(inner, src)
		}
	case "scoped_type_identifier":
		if inner := n.ChildByFieldName("name"); inner != nil {
			return implTypeName(inner, src)
		}
	}
	return n.Utf8Text(src)
}

func hasAncestor(n *ts.Node, kinds ...string) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		k := p.Kind()
		for _, want := range kinds {
			if k == want {
				return true
			}
		}
	}
	return false
}

func nodeLines(n *ts.Node) (start, end int) {
	start = int(n.StartPosition().Row) + 1
	end = int(n.EndPosition().Row) + 1
	if n.EndPosition().Column == 0 && end > start {
		end--
	}
	return start, end
}

func firstLineSignature(src []byte, n *ts.Node) string {
	start := int(n.StartByte())
	if start < 0 {
		start = 0
	}
	if start > len(src) {
		start = len(src)
	}
	lineStart := start
	for lineStart > 0 && src[lineStart-1] != '\n' {
		lineStart--
	}
	rest := src[lineStart:]
	if i := indexNL(rest); i >= 0 {
		rest = rest[:i]
	}
	s := strings.TrimSpace(string(rest))
	runes := []rune(s)
	if len(runes) > maxSignatureRunes {
		s = string(runes[:maxSignatureRunes])
	}
	return s
}

func indexNL(b []byte) int {
	for i, c := range b {
		if c == '\n' {
			return i
		}
	}
	return -1
}

func walkIdentifiers(n *ts.Node, src []byte, startLine, endLine int, pruneRange bool, kw map[string]struct{}, visit func(name string, line int)) {
	if n == nil {
		return
	}
	ns, ne := nodeLines(n)
	if pruneRange && (ne < startLine || ns > endLine) {
		return
	}
	kind := n.Kind()
	if isNoiseKind(kind) {
		return
	}
	if isIdentKind(kind) {
		text := n.Utf8Text(src)
		if text != "" {
			if _, banned := kw[text]; !banned {
				visit(text, ns)
			}
		}
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		walkIdentifiers(n.NamedChild(i), src, startLine, endLine, pruneRange, kw, visit)
	}
}

func isIdentKind(kind string) bool {
	switch kind {
	case "identifier", "field_identifier", "type_identifier", "namespace_identifier", "package_identifier":
		return true
	default:
		return false
	}
}

func isNoiseKind(kind string) bool {
	switch kind {
	case "comment", "line_comment", "block_comment",
		"string", "string_literal", "raw_string_literal", "interpreted_string_literal",
		"char_literal", "rune_literal", "concatenated_string", "system_lib_string",
		"string_content", "escape_sequence", "interpreted_string_literal_content":
		return true
	default:
		return false
	}
}
