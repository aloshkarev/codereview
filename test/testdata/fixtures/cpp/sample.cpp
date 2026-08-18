// sample.cpp — tree-sitter fixture for C++ symbol extraction.
//
// Constructs: a namespace, a class with two methods and a field,
// a free function template, a call chain, a named enum, and an
// out-of-line namespace-qualified free function (same syntax as a method).

namespace geom {

class Rect {
 public:
  int width;

  int area() const {
    return width * height_;
  }

  int grow(int delta) {
    width += delta;
    height_ += delta;
    return area();
  }

 private:
  int height_;
};

template <typename T>
T twice(T value) {
  return value + value;
}

int scale(int n) {
  return twice(n);
}

}  // namespace geom

int main() {
  geom::Rect r;
  r.width = 3;
  r.grow(1);
  return geom::scale(r.area());
}

class Box {
 public:
  int side;
};

int Box::volume() {
  return side * side * side;
}

int geom::Rect::perimeter() const {
  return 2 * (width + height_);
}

enum Color {
  Red,
  Green
};

int util::free_fn() {
  return 0;
}
