package llm

import (
	"context"
	"fmt"
	"sync"
)

type Fake struct {
	mu        sync.Mutex
	responses map[string]string
	Requests  []Request
	usage     Usage
}

func NewFake(responses map[string]string) *Fake {
	cp := make(map[string]string, len(responses))
	for k, v := range responses {
		cp[k] = v
	}
	return &Fake{responses: cp}
}

func (f *Fake) Complete(ctx context.Context, req Request) (Response, error) {
	if f == nil {
		return Response{}, fmt.Errorf("llm: nil fake")
	}
	if err := ctx.Err(); err != nil {
		return Response{}, fmt.Errorf("llm: %w", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, req)
	text, ok := f.responses[req.Role]
	if !ok {
		return Response{}, fmt.Errorf("llm fake: no response for role %q", req.Role)
	}
	if req.Schema != nil {
		extracted, err := ExtractJSON(text)
		if err != nil {
			return Response{}, err
		}
		extracted, err = DropUnknownEnumItems(req.Schema.JSON, extracted)
		if err != nil {
			return Response{}, err
		}
		if err := Validate(req.Schema.JSON, extracted); err != nil {
			return Response{}, err
		}
		text = string(extracted)
	}
	f.usage.CompletionsByTier[TierExtract]++
	return Response{Text: text, Model: "fake", Attempts: 1, Tier: TierExtract}, nil
}

func (f *Fake) Usage() Usage {
	if f == nil {
		return Usage{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.usage
}

func (f *Fake) Close() error { return nil }

var _ Completer = (*Fake)(nil)
