// sample.go — tree-sitter fixture for Go symbol extraction.
//
// Constructs:
//   - a named struct type (type_spec)
//   - a method with a value receiver (method_declaration)
//   - two functions (function_declaration)
//   - a call chain from Combine to add and Point.Sum
//
// The body of Combine is the call-site range used by ReferencedIdentifiers
// tests. The package clause is file-scope and has no enclosing definition.
package sample

type Point struct {
	X int
	Y int
}

func (p Point) Sum() int {
	// Innermost enclosing definition for this body is Sum, not Point.
	return p.X + p.Y
}

func add(a, b int) int {
	// Body-only range must not report the function's own name.
	return a + b
}

func Combine(p Point) int {
	// Call site: add and Sum are referenced; keywords are not.
	return add(p.Sum(), 1)
}

func formatPoint(p Point) string {
	// Extra free function so the fixture sits in the 40–90 line band.
	if p.X == 0 && p.Y == 0 {
		return "origin"
	}
	return "point"
}

// fileScopeSentinel is a comment-only region at package scope.

type Speaker interface {
	Speak()
}

type Alias = int
