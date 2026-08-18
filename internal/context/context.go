package context

import (
	gocontext "context"
	"fmt"
)

type Kind string

const (
	KindDefinitions Kind = "definitions"
	KindCallers     Kind = "callers"
	KindImpact      Kind = "impact"
	KindTests       Kind = "tests"
	KindAPIContract Kind = "api_contract"
)

type Freshness string

const (
	FreshnessFresh   Freshness = "fresh"
	FreshnessPartial Freshness = "partial"
	FreshnessStale   Freshness = "stale"
	FreshnessUnknown Freshness = "unknown"
)

type Request struct {
	RepoRoot     string
	Path         string
	Symbol       string
	StartLine    int
	EndLine      int
	Kind         Kind
	BudgetTokens int
}

type Item struct {
	Provider  string
	Kind      Kind
	Path      string
	StartLine int
	EndLine   int
	Symbol    string
	Content   string
}

type Pack struct {
	Items           []Item
	Freshness       Freshness
	Providers       []string
	TokensEstimated int
	Notes           []string
	// Dropped is the number of items omitted before packing. Render adds
	// this to ContextDropped so a caller cap is visible in the prompt.
	Dropped int
}

// Provider supplies a context pack for one Request. Implementations must be
// safe for concurrent Fetch. Close releases any process or connection the
// provider owns; it must be idempotent.
type Provider interface {
	Name() string
	Fetch(ctx gocontext.Context, req Request) (Pack, error)
	Close() error
}

type multi struct {
	providers []Provider
}

// Multi fans out Fetch to providers in the given order, concatenates items,
// and reduces freshness to the worst label present (fresh > partial > stale >
// unknown). A provider error is recorded in Pack.Notes and does not fail the
// fetch as long as one provider produced a pack.
func Multi(providers ...Provider) Provider {
	return &multi{providers: providers}
}

func (m *multi) Name() string { return "multi" }

func (m *multi) Fetch(ctx gocontext.Context, req Request) (Pack, error) {
	if err := ctx.Err(); err != nil {
		return Pack{}, fmt.Errorf("fetch multi: %w", err)
	}
	var out Pack
	var lastErr error
	failed, succeeded := 0, 0
	for _, p := range m.providers {
		if p == nil {
			continue
		}
		pack, err := p.Fetch(ctx, req)
		if err != nil {
			failed++
			lastErr = err
			out.Notes = append(out.Notes, fmt.Sprintf("%s: %v", p.Name(), err))
			continue
		}
		succeeded++
		out.Items = append(out.Items, pack.Items...)
		if len(pack.Providers) > 0 {
			out.Providers = append(out.Providers, pack.Providers...)
		} else {
			out.Providers = append(out.Providers, p.Name())
		}
		out.Notes = append(out.Notes, pack.Notes...)
		if succeeded == 1 {
			out.Freshness = pack.Freshness
		} else {
			out.Freshness = WorseFreshness(out.Freshness, pack.Freshness)
		}
	}
	if succeeded == 0 {
		if lastErr == nil {
			return Pack{}, fmt.Errorf("all %d context providers failed", failed)
		}
		return Pack{}, fmt.Errorf("all %d context providers failed: %w", failed, lastErr)
	}
	if req.BudgetTokens > 0 {
		out.Items, out.TokensEstimated = PackItems(out.Items, req.BudgetTokens)
	} else {
		for _, it := range out.Items {
			out.TokensEstimated += EstimateTokens(it.Content)
		}
	}
	return out, nil
}

func (m *multi) Close() error {
	var first error
	for _, p := range m.providers {
		if p == nil {
			continue
		}
		if err := p.Close(); err != nil && first == nil {
			first = fmt.Errorf("close %s: %w", p.Name(), err)
		}
	}
	return first
}

// WorseFreshness returns the more pessimistic of two labels.
// Rank, worst to best: unknown, stale, partial, fresh. Empty and
// unrecognised tokens rank as unknown so a mixed fetch cannot look
// fresher than its weakest source.
func WorseFreshness(a, b Freshness) Freshness {
	if freshnessRank(a) >= freshnessRank(b) {
		return a
	}
	return b
}

func freshnessRank(f Freshness) int {
	switch f {
	case FreshnessFresh:
		return 0
	case FreshnessPartial:
		return 1
	case FreshnessStale:
		return 2
	case FreshnessUnknown:
		return 3
	default:
		return 3
	}
}
