package context

import (
	"strings"
	"testing"
)

func TestEstimateTokensIsLenOverFourPlusOne(t *testing.T) {
	if got := EstimateTokens(""); got != 1 {
		t.Errorf("EstimateTokens(\"\") = %d, want 1", got)
	}
	if got := EstimateTokens("abcd"); got != 2 {
		t.Errorf("EstimateTokens(\"abcd\") = %d, want 2 (4/4+1)", got)
	}
	if got := EstimateTokens("abcdefgh"); got != 3 {
		t.Errorf("EstimateTokens(\"abcdefgh\") = %d, want 3 (8/4+1)", got)
	}
}

func TestEstimateTokensMonotonic(t *testing.T) {
	prev := 0
	s := ""
	for i := 0; i < 64; i++ {
		s += "a"
		got := EstimateTokens(s)
		if got < prev {
			t.Fatalf("EstimateTokens not monotonic: len %d -> %d, len %d -> %d", i, prev, i+1, got)
		}
		prev = got
	}
}

func TestPackItemsKeepsInOrderUntilBudgetExhausted(t *testing.T) {
	items := []Item{
		{Path: "a.go", Content: "aaaa"}, // EstimateTokens = 2
		{Path: "b.go", Content: "bbbb"}, // 2
		{Path: "c.go", Content: "cccc"}, // 2
	}
	kept, total := PackItems(items, 5)
	if len(kept) != 2 {
		t.Fatalf("kept %d items %v, want 2 (budget 5 fits two items of 2)", len(kept), pathsOf(kept))
	}
	if kept[0].Path != "a.go" || kept[1].Path != "b.go" {
		t.Errorf("kept paths %v, want [a.go b.go] in given order", pathsOf(kept))
	}
	if total != EstimateTokens("aaaa")+EstimateTokens("bbbb") {
		t.Errorf("total = %d, want %d", total, EstimateTokens("aaaa")+EstimateTokens("bbbb"))
	}
}

func TestPackItemsAlwaysKeepsAtLeastOneTruncatedItem(t *testing.T) {
	items := []Item{
		{Path: "big.go", Content: "line-one\nline-two\nline-three"},
		{Path: "other.go", Content: "x"},
	}
	// A budget smaller than the whole first item, but large enough for the
	// first line plus the truncation marker.
	firstLine := "line-one"
	marker := "... truncated"
	truncated := firstLine + "\n" + marker
	budget := EstimateTokens(truncated)
	if budget >= EstimateTokens(items[0].Content) {
		t.Fatalf("test budget %d is not smaller than the full first item %d", budget, EstimateTokens(items[0].Content))
	}

	kept, total := PackItems(items, budget)
	if len(kept) != 1 {
		t.Fatalf("kept %d items %v, want 1 truncated item", len(kept), pathsOf(kept))
	}
	if kept[0].Path != "big.go" {
		t.Errorf("kept path %q, want big.go", kept[0].Path)
	}
	if !strings.HasSuffix(kept[0].Content, marker) {
		t.Errorf("truncated content %q does not end with %q", kept[0].Content, marker)
	}
	if strings.Contains(kept[0].Content, "line-two") {
		t.Errorf("truncation kept line-two, want a line-boundary cut after line-one: %q", kept[0].Content)
	}
	if total != EstimateTokens(kept[0].Content) {
		t.Errorf("total = %d, want EstimateTokens of kept content %d", total, EstimateTokens(kept[0].Content))
	}
}

func TestPackItemsZeroBudgetKeepsAll(t *testing.T) {
	items := []Item{
		{Path: "a.go", Content: "aaaa"},
		{Path: "b.go", Content: "bbbb"},
	}
	kept, total := PackItems(items, 0)
	if len(kept) != 2 {
		t.Fatalf("budget 0 kept %d items, want all 2 (unlimited)", len(kept))
	}
	want := EstimateTokens("aaaa") + EstimateTokens("bbbb")
	if total != want {
		t.Errorf("total = %d, want %d", total, want)
	}
}

func TestPackItemsFirstLineAloneExceedsBudget(t *testing.T) {
	items := []Item{
		{Path: "big.go", Content: strings.Repeat("x", 200)},
		{Path: "other.go", Content: "y"},
	}
	budget := 1
	if EstimateTokens(items[0].Content) <= budget {
		t.Fatal("test setup: first item must exceed budget")
	}
	kept, total := PackItems(items, budget)
	if len(kept) != 1 {
		t.Fatalf("kept %d items, want 1", len(kept))
	}
	if kept[0].Content != truncatedMarker {
		t.Errorf("Content = %q, want exactly %q", kept[0].Content, truncatedMarker)
	}
	if total != EstimateTokens(truncatedMarker) {
		t.Errorf("total = %d, want EstimateTokens of marker %d", total, EstimateTokens(truncatedMarker))
	}
}

func TestPackItemsContentWithoutNewline(t *testing.T) {
	fit := Item{Path: "a.go", Content: "abcd"}
	kept, total := PackItems([]Item{fit}, 10)
	if len(kept) != 1 || kept[0].Content != "abcd" {
		t.Errorf("fitting no-newline: kept %#v, want whole content", kept)
	}
	if total != EstimateTokens("abcd") {
		t.Errorf("fitting total = %d, want %d", total, EstimateTokens("abcd"))
	}

	big := Item{Path: "b.go", Content: strings.Repeat("y", 200)}
	budget := 2
	if EstimateTokens(big.Content) <= budget {
		t.Fatal("test setup: no-newline content must exceed budget")
	}
	kept, total = PackItems([]Item{big}, budget)
	if len(kept) != 1 {
		t.Fatalf("exceeding no-newline kept %d, want 1", len(kept))
	}
	if kept[0].Content != truncatedMarker {
		t.Errorf("exceeding no-newline Content = %q, want exactly %q", kept[0].Content, truncatedMarker)
	}
	if total != EstimateTokens(truncatedMarker) {
		t.Errorf("exceeding total = %d, want %d", total, EstimateTokens(truncatedMarker))
	}
}

func pathsOf(items []Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Path
	}
	return out
}
