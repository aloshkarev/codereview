"""sample.py — tree-sitter fixture for Python symbol extraction.

Constructs: a class with two methods, a module-level function, a decorated
function, and a call. The class methods are the innermost enclosing
definition for lines inside their bodies.
"""


class Counter:
    def __init__(self, value):
        self.value = value

    def add(self, n):
        return self.value + n


def total(c):
    # Call site: callee add, not keywords such as return or def.
    return c.add(1)


def mark(fn):
    return fn


@mark
def tagged():
    return 0


def unused_helper():
    # File-scope neighbour of tagged(); not a call site.
    return tagged()


def origin_label():
    # Extra module-level function so the fixture sits in the 40–90 line band.
    if tagged() == 0:
        return "zero"
    return "nonzero"


# Module-level comment: no enclosing definition.
