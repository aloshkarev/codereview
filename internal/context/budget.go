package context

import "strings"

const truncatedMarker = "... truncated"

// EstimateTokens is a deliberate cheap approximation: the model's tokenizer
// is not available in-process. It is used only for packing budgets, never
// for billing. The formula is len(s)/4 + 1, which tracks ASCII volume
// closely enough to keep small-model prompts inside a token cap.
func EstimateTokens(s string) int {
	return len(s)/4 + 1
}

// PackItems keeps items in the given order until budgetTokens is exhausted.
// A budget of zero or less is unlimited. At least one item is always kept:
// if the first item alone exceeds the budget, its Content is cut at a line
// boundary and a "... truncated" line is appended.
func PackItems(items []Item, budgetTokens int) ([]Item, int) {
	if len(items) == 0 {
		return nil, 0
	}
	if budgetTokens <= 0 {
		total := 0
		out := make([]Item, len(items))
		copy(out, items)
		for _, it := range out {
			total += EstimateTokens(it.Content)
		}
		return out, total
	}
	kept := make([]Item, 0, len(items))
	total := 0
	for _, it := range items {
		cost := EstimateTokens(it.Content)
		if total+cost <= budgetTokens {
			kept = append(kept, it)
			total += cost
			continue
		}
		if len(kept) == 0 {
			truncated := it
			truncated.Content = truncateContent(it.Content, budgetTokens)
			return []Item{truncated}, EstimateTokens(truncated.Content)
		}
		break
	}
	return kept, total
}

func truncateContent(content string, budget int) string {
	if EstimateTokens(content) <= budget {
		return content
	}
	lines := strings.Split(content, "\n")
	n := 0
	for n < len(lines) {
		candidate := strings.Join(lines[:n+1], "\n") + "\n" + truncatedMarker
		if EstimateTokens(candidate) > budget {
			break
		}
		n++
	}
	if n == 0 {
		return truncatedMarker
	}
	return strings.Join(lines[:n], "\n") + "\n" + truncatedMarker
}
