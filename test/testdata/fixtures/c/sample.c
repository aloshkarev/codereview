/* sample.c — tree-sitter fixture for C symbol extraction.
 * Constructs: two functions, a struct, a #define macro, a static global,
 * a function that calls the other, and a named enum.
 */

#ifndef SAMPLE_C_H
#define SAMPLE_C_H

#define MAX_ITEMS 16

struct Point {
	int x;
	int y;
};

static int g_count;

int add(int a, int b)
{
	return a + b;
}

int sum_points(struct Point p)
{
	/* Call site for ReferencedIdentifiers. */
	return add(p.x, p.y);
}

int main(void)
{
	struct Point origin;

	origin.x = 1;
	origin.y = 2;
	g_count = sum_points(origin);
	if (g_count > MAX_ITEMS) {
		return 1;
	}
	return 0;
}

enum Color {
	RED,
	GREEN
};

#endif /* SAMPLE_C_H */
