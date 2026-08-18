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
type Symbol struct {
	Name      string
	Kind      SymbolKind
	Path      string
	StartLine int
	EndLine   int
	Receiver  string
	Signature string
}

const maxSignatureRunes = 200
