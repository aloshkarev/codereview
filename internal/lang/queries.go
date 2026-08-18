package lang

import "gitlab.local/tools/codereview/internal/model"

// Query capture names are @name, @def and optional @receiver as required
// by the extraction contract. Kind is derived from the @def node and its
// ancestors, not from extra captures.

const queryC = `
(function_definition
  declarator: (function_declarator
    declarator: (identifier) @name)) @def

(struct_specifier
  name: (type_identifier) @name
  body: (field_declaration_list)) @def

(preproc_def
  name: (identifier) @name) @def

(declaration
  declarator: (identifier) @name) @def

(declaration
  declarator: (init_declarator
    declarator: (identifier) @name)) @def

(enum_specifier
  name: (type_identifier) @name
  body: (enumerator_list)) @def
`

const queryCPP = `
(namespace_definition
  name: (namespace_identifier) @name) @def

(class_specifier
  name: (type_identifier) @name
  body: (field_declaration_list)) @def

(struct_specifier
  name: (type_identifier) @name
  body: (field_declaration_list)) @def

(function_definition
  declarator: (function_declarator
    declarator: (field_identifier) @name)) @def

(function_definition
  declarator: (function_declarator
    declarator: (identifier) @name)) @def

(function_definition
  declarator: (function_declarator
    declarator: (qualified_identifier) @name)) @def

(field_declaration
  declarator: (field_identifier) @name) @def

(field_declaration
  declarator: (function_declarator
    declarator: (field_identifier) @name)) @def

(enum_specifier
  name: (type_identifier) @name
  body: (enumerator_list)) @def
`

const queryRust = `
(struct_item
  name: (type_identifier) @name) @def

(trait_item
  name: (type_identifier) @name) @def

(function_item
  name: (identifier) @name) @def

(function_signature_item
  name: (identifier) @name) @def

(enum_item
  name: (type_identifier) @name) @def

(type_item
  name: (type_identifier) @name) @def
`

const queryGo = `
(function_declaration
  name: (identifier) @name) @def

(method_declaration
  receiver: (parameter_list
    (parameter_declaration
      type: (type_identifier) @receiver))
  name: (field_identifier) @name) @def

(method_declaration
  receiver: (parameter_list
    (parameter_declaration
      type: (pointer_type
        (type_identifier) @receiver)))
  name: (field_identifier) @name) @def

(type_spec
  name: (type_identifier) @name) @def

(type_alias
  name: (type_identifier) @name) @def
`

const queryPython = `
(function_definition
  name: (identifier) @name) @def

(class_definition
  name: (identifier) @name) @def
`

func querySource(lang model.Language) (string, bool) {
	switch lang {
	case model.LangC:
		return queryC, true
	case model.LangCPP:
		return queryCPP, true
	case model.LangRust:
		return queryRust, true
	case model.LangGo:
		return queryGo, true
	case model.LangPython:
		return queryPython, true
	default:
		return "", false
	}
}

func keywordSet(lang model.Language) map[string]struct{} {
	switch lang {
	case model.LangC:
		return keywordsC
	case model.LangCPP:
		return keywordsCPP
	case model.LangRust:
		return keywordsRust
	case model.LangGo:
		return keywordsGo
	case model.LangPython:
		return keywordsPython
	default:
		return nil
	}
}

func setOf(words ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(words))
	for _, w := range words {
		m[w] = struct{}{}
	}
	return m
}

var keywordsC = setOf(
	"auto", "break", "case", "char", "const", "continue", "default", "do",
	"double", "else", "enum", "extern", "float", "for", "goto", "if",
	"inline", "int", "long", "register", "restrict", "return", "short",
	"signed", "sizeof", "static", "struct", "switch", "typedef", "union",
	"unsigned", "void", "volatile", "while", "_Bool", "_Complex", "_Imaginary",
)

var keywordsCPP = setOf(
	"alignas", "alignof", "and", "and_eq", "asm", "auto", "bitand", "bitor",
	"bool", "break", "case", "catch", "char", "char8_t", "char16_t", "char32_t",
	"class", "compl", "concept", "const", "consteval", "constexpr", "constinit",
	"const_cast", "continue", "co_await", "co_return", "co_yield", "decltype",
	"default", "delete", "do", "double", "dynamic_cast", "else", "enum",
	"explicit", "export", "extern", "false", "float", "for", "friend", "goto",
	"if", "inline", "int", "long", "mutable", "namespace", "new", "noexcept",
	"not", "not_eq", "nullptr", "operator", "or", "or_eq", "private",
	"protected", "public", "register", "reinterpret_cast", "requires",
	"return", "short", "signed", "sizeof", "static", "static_assert",
	"static_cast", "struct", "switch", "template", "this", "thread_local",
	"throw", "true", "try", "typedef", "typeid", "typename", "union",
	"unsigned", "using", "virtual", "void", "volatile", "wchar_t", "while",
	"xor", "xor_eq", "override", "final",
)

var keywordsRust = setOf(
	"as", "async", "await", "break", "const", "continue", "crate", "dyn",
	"else", "enum", "extern", "false", "fn", "for", "if", "impl", "in",
	"let", "loop", "match", "mod", "move", "mut", "pub", "ref", "return",
	"self", "Self", "static", "struct", "super", "trait", "true", "type",
	"union", "unsafe", "use", "where", "while",
)

var keywordsGo = setOf(
	"break", "case", "chan", "const", "continue", "default", "defer", "else",
	"fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
	"map", "package", "range", "return", "select", "struct", "switch", "type",
	"var",
)

var keywordsPython = setOf(
	"False", "None", "True", "and", "as", "assert", "async", "await", "break",
	"class", "continue", "def", "del", "elif", "else", "except", "finally",
	"for", "from", "global", "if", "import", "in", "is", "lambda", "nonlocal",
	"not", "or", "pass", "raise", "return", "try", "while", "with", "yield",
)
