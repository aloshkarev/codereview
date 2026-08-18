package context

import (
	"encoding/json"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func packFromToolResult(res *mcp.CallToolResult) ([]Item, Freshness, []string) {
	if res == nil {
		return nil, FreshnessUnknown, []string{"empty MCP tool result"}
	}
	var items []Item
	freshness := FreshnessUnknown
	var notes []string
	foundFreshness := false
	for _, c := range res.Content {
		tc, ok := c.(*mcp.TextContent)
		if !ok || tc.Text == "" {
			continue
		}
		parsed, fresh, noted, hadFresh := parseToolText(tc.Text)
		items = append(items, parsed...)
		if hadFresh {
			if !foundFreshness {
				freshness = fresh
				foundFreshness = true
			} else {
				freshness = WorseFreshness(freshness, fresh)
			}
		}
		notes = append(notes, noted...)
	}
	if !foundFreshness {
		freshness = FreshnessUnknown
	}
	return items, freshness, notes
}

func parseToolText(text string) ([]Item, Freshness, []string, bool) {
	var raw any
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return []Item{{Content: text}}, FreshnessUnknown, []string{"unrecognised MCP payload shape"}, false
	}
	fresh, had := freshnessFrom(raw)
	items := itemsFrom(raw)
	if len(items) == 0 {
		if hasEmptyItemsArray(raw) {
			return nil, fresh, nil, had
		}
		return []Item{{Content: text}}, fresh, []string{"unrecognised MCP payload shape"}, had
	}
	return items, fresh, nil, had
}

func hasEmptyItemsArray(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	arr, ok := m["items"].([]any)
	if ok {
		return len(arr) == 0
	}
	if data, ok := m["data"]; ok {
		return hasEmptyItemsArray(data)
	}
	return false
}

func itemsFrom(v any) []Item {
	switch t := v.(type) {
	case []any:
		return itemsFromArray(t)
	case map[string]any:
		if arr, ok := t["items"].([]any); ok {
			return itemsFromArray(arr)
		}
		if data, ok := t["data"]; ok {
			return itemsFrom(data)
		}
		if it, ok := itemFromMap(t); ok {
			return []Item{it}
		}
	}
	return nil
}

func itemsFromArray(arr []any) []Item {
	out := make([]Item, 0, len(arr))
	for _, el := range arr {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		if it, ok := itemFromMap(m); ok {
			out = append(out, it)
		}
	}
	return out
}

func itemFromMap(m map[string]any) (Item, bool) {
	content := asString(m["content"])
	if content == "" {
		content = asString(m["snippet"])
	}
	it := Item{
		Path:      asString(m["path"]),
		Symbol:    asString(m["symbol"]),
		StartLine: asIntField(m, "start_line", "startLine"),
		EndLine:   asIntField(m, "end_line", "endLine"),
		Content:   content,
	}
	if it.Path == "" && it.Content == "" && it.Symbol == "" {
		return Item{}, false
	}
	return it, true
}

func freshnessFrom(v any) (Freshness, bool) {
	var acc Freshness
	found := false
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if raw, ok := t["freshness"]; ok {
				if s, ok := raw.(string); ok {
					f := parseFreshnessLabel(s)
					if !found {
						acc = f
						found = true
					} else {
						acc = WorseFreshness(acc, f)
					}
				}
			}
			for k, child := range t {
				if k == "freshness" {
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range t {
				walk(child)
			}
		}
	}
	walk(v)
	if !found {
		return FreshnessUnknown, false
	}
	return acc, true
}

func parseFreshnessLabel(s string) Freshness {
	switch Freshness(s) {
	case FreshnessFresh, FreshnessPartial, FreshnessStale, FreshnessUnknown:
		return Freshness(s)
	default:
		return FreshnessUnknown
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asIntField(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return asInt(v)
		}
	}
	return 0
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0
		}
		return int(i)
	case string:
		i, err := strconv.Atoi(n)
		if err != nil {
			return 0
		}
		return i
	default:
		return 0
	}
}
