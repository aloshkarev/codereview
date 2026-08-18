// sample.rs — tree-sitter fixture for Rust symbol extraction.
//
// Constructs:
//   - a struct_item
//   - an impl_item with two function_item methods
//   - a free function_item
//   - a trait_item with one method
//   - a call to an impl method
//
// File-scope comments have no enclosing definition.

struct Counter {
    value: i32,
}

impl Counter {
    fn new(value: i32) -> Self {
        Self { value }
    }

    fn add(&self, n: i32) -> i32 {
        self.value + n
    }
}

trait Adder {
    fn add_one(&self) -> i32;
}

fn total(c: &Counter) -> i32 {
    // Call site: method add on Counter.
    c.add(1)
}

fn main() {
    let c = Counter::new(3);
    let n = total(&c);
    let _ = n;
}

// File-scope comment: no enclosing definition.

enum Color {
    Red,
    Blue,
}

type Alias = i32;
