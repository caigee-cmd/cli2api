package qoder

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/stream"
)

// This file keeps the pre-fold tool-tag pipeline as an equivalence oracle.
// Production runs recovery inside one typed Cosy walk; the reference below is
// the old shape (map walk -> remarshal a Cosy envelope -> io.Pipe -> typed
// walk) so tests can prove both produce the same client bytes.

func walkUpstreamReference(r io.Reader, fn func(map[string]any) error) error {
	scanner, release := stream.NewScanner(r, 4<<20)
	defer release()
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			// Explicit terminator: finish without waiting for transport EOF.
			return nil
		}
		if data == "" {
			continue
		}
		// Unwrap Cosy envelopes without a second map for the outer frame;
		// tool-tag recovery still needs map[string]any for passthrough emit.
		raw := unwrapCosyBytes([]byte(data))
		var body map[string]any
		if json.Unmarshal(raw, &body) != nil {
			continue
		}
		if err := fn(body); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// recoverToolTagStreamReference rewrites a Cosy SSE body so fake-XML `<tool_call>`
// content echoes become structured tool_calls before writeOpenAIChunks sees
// them (hub e6e7622). This is a fallback only: once the upstream has already
// emitted structured tool_calls (with or without finish/usage), content is
// never held for tag recovery. Undeclared tools pass through unchanged.
func recoverToolTagStreamReference(src io.Reader, names ...map[string]struct{}) io.ReadCloser {
	var allowed map[string]struct{}
	if len(names) > 0 {
		allowed = names[0]
	}
	if len(allowed) == 0 {
		if closer, ok := src.(io.ReadCloser); ok {
			return closer
		}
		return io.NopCloser(src)
	}
	pr, pw := io.Pipe()
	go func() {
		err := rewriteToolTagFramesReference(pw, src, allowed)
		_ = pw.CloseWithError(err)
	}()
	return pr
}

func rewriteToolTagFramesReference(w io.Writer, src io.Reader, allowed map[string]struct{}) error {
	var hold strings.Builder
	holding := false
	var holdTail string
	finished := false
	// Once Cosy has sent real tool_calls, skip tag recovery for the rest of
	// the stream so we do not second-guess a valid upstream protocol.
	sawStructuredTools := false

	emitBody := func(body map[string]any) error {
		payload, err := json.Marshal(map[string]any{"body": body})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
		return err
	}

	flushHold := func(finish string) error {
		buf := hold.String() + holdTail
		hold.Reset()
		holdTail = ""
		holding = false
		if buf == "" {
			return nil
		}
		if clean, tools, ok := recoverToolTagsFromContent(buf, nil, allowed); ok {
			if clean != "" {
				if err := emitBody(map[string]any{
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": clean}, "finish_reason": nil}},
				}); err != nil {
					return err
				}
			}
			var decoded any
			if json.Unmarshal(tools, &decoded) == nil {
				if err := emitBody(map[string]any{
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": decoded}, "finish_reason": nil}},
				}); err != nil {
					return err
				}
			}
			if finish == "" || finish == "stop" {
				finish = "tool_calls"
			}
			if finish != "" {
				finished = true
				return emitBody(map[string]any{
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}},
				})
			}
			return nil
		}
		return emitBody(map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": buf}, "finish_reason": emptyOrNil(finish)}},
		})
	}

	passthroughContent := func(frame upstreamFrame, body map[string]any) error {
		out := map[string]any{}
		delta := map[string]any{}
		if frame.content != "" {
			delta["content"] = frame.content
		}
		if frame.reasoning != "" {
			delta["reasoning_content"] = frame.reasoning
		}
		out["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": emptyOrNil(frame.finish)}}
		if len(frame.usage) > 0 {
			var usage any
			if json.Unmarshal(frame.usage, &usage) == nil {
				out["usage"] = usage
			}
		}
		if frame.finish != "" {
			finished = true
		}
		if frame.content == "" && frame.reasoning == "" && frame.finish == "" && frame.usage == nil {
			return nil
		}
		// Prefer the original body when it already carries the same payload so
		// unknown choice/usage members survive the passthrough.
		if frame.content == "" && frame.reasoning == "" && len(frame.tools) == 0 {
			return emitBody(body)
		}
		return emitBody(out)
	}

	err := walkUpstreamReference(src, func(body map[string]any) error {
		frame := frameFromBody(body, nil)
		// Pass errors / usage / structured tools / reasoning through; only
		// content is subject to tool-tag hold, and only as a fallback.
		if frame.errText != "" && frame.content == "" && frame.reasoning == "" && len(frame.tools) == 0 {
			if holding {
				if err := flushHold(""); err != nil {
					return err
				}
			}
			return emitBody(body)
		}
		if len(frame.tools) > 0 {
			sawStructuredTools = true
			if holding {
				// Structured tools win: abandon any tag hold as plain content.
				buf := hold.String() + holdTail
				hold.Reset()
				holdTail = ""
				holding = false
				if strings.TrimSpace(buf) != "" {
					if err := emitBody(map[string]any{
						"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": buf}, "finish_reason": nil}},
					}); err != nil {
						return err
					}
				}
			}
			frame.tools = repairToolCallArgumentsJSON(frame.tools)
			var decoded any
			_ = json.Unmarshal(frame.tools, &decoded)
			delta := map[string]any{}
			if frame.reasoning != "" {
				delta["reasoning_content"] = frame.reasoning
			}
			if decoded != nil {
				delta["tool_calls"] = decoded
			}
			out := map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": emptyOrNil(frame.finish)}},
			}
			if len(frame.usage) > 0 {
				var usage any
				if json.Unmarshal(frame.usage, &usage) == nil {
					out["usage"] = usage
				}
			}
			if frame.finish != "" {
				finished = true
			}
			return emitBody(out)
		}

		// Upstream already spoke structured tools: never hold later content for
		// fake-XML recovery, and never rewrite finish/usage that Cosy sent.
		if sawStructuredTools {
			return passthroughContent(frame, body)
		}

		piece := holdTail + frame.content
		holdTail = ""

		if !holding {
			tail := toolTagTailHold(piece)
			bodyText := piece
			if tail != "" {
				bodyText = piece[:len(piece)-len(tail)]
			}
			candidate := bodyText + tail
			if strings.Contains(strings.ToLower(candidate), toolCallOpen) || (tail != "" && strings.Contains(candidate, "<")) {
				if toolTagCandidate(candidate) || strings.Contains(strings.ToLower(candidate), toolCallOpen) {
					holding = true
					hold.WriteString(bodyText)
					holdTail = tail
					if frame.reasoning != "" {
						if err := emitBody(map[string]any{
							"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": frame.reasoning}, "finish_reason": nil}},
						}); err != nil {
							return err
						}
					}
					if frame.finish != "" {
						return flushHold(frame.finish)
					}
					if len(frame.usage) > 0 {
						var usage any
						if json.Unmarshal(frame.usage, &usage) == nil {
							_ = emitBody(map[string]any{"usage": usage, "choices": []any{}})
						}
					}
					return nil
				}
			}
			holdTail = tail
			out := map[string]any{}
			delta := map[string]any{}
			if bodyText != "" {
				delta["content"] = bodyText
			}
			if frame.reasoning != "" {
				delta["reasoning_content"] = frame.reasoning
			}
			out["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": emptyOrNil(frame.finish)}}
			if len(frame.usage) > 0 {
				var usage any
				if json.Unmarshal(frame.usage, &usage) == nil {
					out["usage"] = usage
				}
			}
			if frame.finish != "" {
				finished = true
			}
			if bodyText == "" && frame.reasoning == "" && frame.finish == "" && frame.usage == nil {
				return nil
			}
			return emitBody(out)
		}

		hold.WriteString(piece)
		if frame.reasoning != "" {
			if err := emitBody(map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": frame.reasoning}, "finish_reason": nil}},
			}); err != nil {
				return err
			}
		}
		if frame.finish != "" {
			return flushHold(frame.finish)
		}
		if !toolTagCandidate(hold.String()) {
			return flushHold("")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if holding {
		if err := flushHold(""); err != nil {
			return err
		}
	}
	if !finished {
		// writeOpenAIChunks salvages tool_calls when tools were present and
		// upstream never sent a finish; it does not invent finish_reason "stop".
	}
	return nil
}
