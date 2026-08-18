package pipeline

import (
	"strings"
	"sync"

	tslang "gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/model"
)

var (
	hunkParserOnce sync.Once
	hunkParserInst *tslang.Parser
)

func hunkParser() *tslang.Parser {
	hunkParserOnce.Do(func() {
		hunkParserInst = tslang.NewParser()
	})
	return hunkParserInst
}

// parseHunkTokens parses the new-file view of a hunk (added + context).
// A hunk is a fragment, not a whole file: tree-sitter still yields
// identifiers in recovered subtrees. On an unsupported language or a nil
// tree the returned tokens are empty, so extra classes do not fire.
func parseHunkTokens(lang model.Language, h model.Hunk) tslang.SourceTokens {
	return parseSource(lang, hunkNewSource(h))
}

func parseHunkRemoved(lang model.Language, h model.Hunk) tslang.SourceTokens {
	return parseSource(lang, hunkRemovedSource(h))
}

func parseSource(lang model.Language, src []byte) tslang.SourceTokens {
	if len(strings.TrimSpace(string(src))) == 0 {
		return tslang.SourceTokens{}
	}
	tok, err := hunkParser().SourceTokens(lang, src)
	if err != nil {
		return tslang.SourceTokens{}
	}
	return tok
}

func hunkNewSource(h model.Hunk) []byte {
	var b strings.Builder
	for _, ln := range h.Lines {
		if ln.Kind == model.LineRemoved {
			continue
		}
		b.WriteString(ln.Text)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

func hunkRemovedSource(h model.Hunk) []byte {
	var b strings.Builder
	for _, ln := range h.Lines {
		if ln.Kind != model.LineRemoved {
			continue
		}
		b.WriteString(ln.Text)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

func attachTokens(in RuleInput) RuleInput {
	in.Tokens = parseHunkTokens(in.Language, in.Hunk)
	in.OldTokens = parseHunkRemoved(in.Language, in.Hunk)
	return in
}
