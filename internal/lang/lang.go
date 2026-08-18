package lang

// SymbolKind classifies a definition extracted from a syntax tree.
type SymbolKind string

const (
	SymbolFunction  SymbolKind = "function"
	SymbolMethod    SymbolKind = "method"
	SymbolType      SymbolKind = "type"
	SymbolField     SymbolKind = "field"
	SymbolVariable  SymbolKind = "variable"
	SymbolMacro     SymbolKind = "macro"
	SymbolNamespace SymbolKind = "namespace"
)

// Symbol is a named definition in a source file. Lines are 1-based inclusive.
// NameLine is the 1-based line of the @name capture; it can differ from
// StartLine when the definition span includes a decorator or template head.
type Symbol struct {
	Name      string
	Kind      SymbolKind
	Path      string
	StartLine int
	EndLine   int
	NameLine  int
	Receiver  string
	Signature string
}

// IdentifierOccurrence is one identifier in source. Line is 1-based,
// consistent with Symbol.StartLine.
type IdentifierOccurrence struct {
	Name string
	Line int
}

const maxSignatureRunes = 200
