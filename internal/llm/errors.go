package llm

import (
	"fmt"
)

type HTTPError struct {
	StatusCode int
	Excerpt    string
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "llm: HTTP error"
	}
	if e.Excerpt == "" {
		return fmt.Sprintf("llm: HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("llm: HTTP %d: %s", e.StatusCode, e.Excerpt)
}

type TransportError struct {
	Err error
}

func (e *TransportError) Error() string {
	if e == nil || e.Err == nil {
		return "llm: transport error"
	}
	return fmt.Sprintf("llm: transport: %s", e.Err.Error())
}

func (e *TransportError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type NoChoicesError struct{}

func (e *NoChoicesError) Error() string { return "llm: no choices returned" }

type SchemaError struct {
	Path   string
	Detail string
}

func (e *SchemaError) Error() string {
	if e == nil {
		return "llm: schema violation"
	}
	if e.Path == "" {
		return fmt.Sprintf("llm: schema: %s", e.Detail)
	}
	return fmt.Sprintf("llm: schema %s: %s", e.Path, e.Detail)
}

type tierUnsupportedError struct {
	status int
	err    error
}

func (e *tierUnsupportedError) Error() string {
	if e == nil || e.err == nil {
		return "llm: structured-output tier unsupported"
	}
	return e.err.Error()
}

func (e *tierUnsupportedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}
