// Package legacy bridges internal/translate into core/codec until W22.
package legacy

import (
	"github.com/caigee-cmd/cli2api/internal/core/ir"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatRequestFromIR is a transitional helper (delete with this package at W22).
func ChatRequestFromIR(req ir.Request) translate.ChatRequest {
	out := translate.ChatRequest{Model: req.Params.Model}
	if req.Params.Stream.Present {
		out.Stream = req.Params.Stream.Value
	}
	if req.Params.MaxTokens.Present {
		out.MaxTokens = req.Params.MaxTokens.Value
	}
	if req.Params.ReasoningEffort.Present {
		raw, _ := jsonMarshalString(req.Params.ReasoningEffort.Value)
		out.ReasoningEffort = raw
	}
	return out
}

func jsonMarshalString(s string) ([]byte, error) {
	return []byte(`"` + s + `"`), nil
}
