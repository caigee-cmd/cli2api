package qoder

import (
	"encoding/json"
	"strings"
)

// toolTagRecovery rewrites fake-XML tool_call content echoes into structured
// tool_calls before the chunk writer sees them (hub e6e7622). This is a
// fallback only: once the upstream has already emitted structured tool_calls
// (with or without finish/usage), content is never held for tag recovery.
// Undeclared tools pass through unchanged.
//
// It consumes and produces typed Cosy frames, so recovery runs inside the one
// upstream walk. The previous shape walked the stream into maps, remarshalled
// a synthetic Cosy envelope through an io.Pipe, and decoded that again.
type toolTagRecovery struct {
	allowed            map[string]struct{}
	hold               strings.Builder
	holding            bool
	holdTail           string
	sawStructuredTools bool
}

// cosyDelta builds the single-choice Cosy frame the recovery stage emits.
// An empty finish string is the same as the old "finish_reason": null.
func cosyDelta(part cosyPart, finish string, usage json.RawMessage) cosyPayload {
	return cosyPayload{
		Usage:   usage,
		Choices: []cosyChoice{{FinishReason: finish, Delta: &part}},
	}
}

// step handles one upstream frame and emits zero or more frames downstream.
func (t *toolTagRecovery) step(payload cosyPayload, emit func(cosyPayload) error) error {
	frame := frameFromCosy(payload, nil)
	// Pass errors / usage / structured tools / reasoning through; only
	// content is subject to tool-tag hold, and only as a fallback.
	if frame.errText != "" && frame.content == "" && frame.reasoning == "" && len(frame.tools) == 0 {
		if t.holding {
			if err := t.flushHold("", emit); err != nil {
				return err
			}
		}
		return emit(payload)
	}
	if len(frame.tools) > 0 {
		t.sawStructuredTools = true
		if t.holding {
			// Structured tools win: abandon any tag hold as plain content.
			buf := t.hold.String() + t.holdTail
			t.hold.Reset()
			t.holdTail = ""
			t.holding = false
			if strings.TrimSpace(buf) != "" {
				if err := emit(cosyDelta(cosyPart{Content: buf}, "", nil)); err != nil {
					return err
				}
			}
		}
		tools := repairToolCallArgumentsJSON(frame.tools)
		return emit(cosyDelta(cosyPart{ReasoningContent: frame.reasoning, ToolCalls: tools}, frame.finish, frame.usage))
	}

	// Upstream already spoke structured tools: never hold later content for
	// fake-XML recovery, and never rewrite finish/usage that Cosy sent.
	if t.sawStructuredTools {
		return t.passthroughContent(frame, payload, emit)
	}

	piece := t.holdTail + frame.content
	t.holdTail = ""

	if !t.holding {
		tail := toolTagTailHold(piece)
		bodyText := piece
		if tail != "" {
			bodyText = piece[:len(piece)-len(tail)]
		}
		candidate := bodyText + tail
		if strings.Contains(strings.ToLower(candidate), toolCallOpen) || (tail != "" && strings.Contains(candidate, "<")) {
			if toolTagCandidate(candidate) || strings.Contains(strings.ToLower(candidate), toolCallOpen) {
				t.holding = true
				t.hold.WriteString(bodyText)
				t.holdTail = tail
				if frame.reasoning != "" {
					if err := emit(cosyDelta(cosyPart{ReasoningContent: frame.reasoning}, "", nil)); err != nil {
						return err
					}
				}
				if frame.finish != "" {
					return t.flushHold(frame.finish, emit)
				}
				if len(frame.usage) > 0 {
					_ = emit(cosyPayload{Usage: frame.usage})
				}
				return nil
			}
		}
		t.holdTail = tail
		if bodyText == "" && frame.reasoning == "" && frame.finish == "" && len(frame.usage) == 0 {
			return nil
		}
		return emit(cosyDelta(cosyPart{Content: bodyText, ReasoningContent: frame.reasoning}, frame.finish, frame.usage))
	}

	t.hold.WriteString(piece)
	if frame.reasoning != "" {
		if err := emit(cosyDelta(cosyPart{ReasoningContent: frame.reasoning}, "", nil)); err != nil {
			return err
		}
	}
	if frame.finish != "" {
		return t.flushHold(frame.finish, emit)
	}
	if !toolTagCandidate(t.hold.String()) {
		return t.flushHold("", emit)
	}
	return nil
}

// flush releases any content still held when the upstream stream ends.
func (t *toolTagRecovery) flush(emit func(cosyPayload) error) error {
	if t.holding {
		return t.flushHold("", emit)
	}
	// The chunk writer salvages tool_calls when tools were present and
	// upstream never sent a finish; it does not invent finish_reason "stop".
	return nil
}

func (t *toolTagRecovery) flushHold(finish string, emit func(cosyPayload) error) error {
	buf := t.hold.String() + t.holdTail
	t.hold.Reset()
	t.holdTail = ""
	t.holding = false
	if buf == "" {
		return nil
	}
	if clean, tools, ok := recoverToolTagsFromContent(buf, nil, t.allowed); ok {
		if clean != "" {
			if err := emit(cosyDelta(cosyPart{Content: clean}, "", nil)); err != nil {
				return err
			}
		}
		if json.Valid(tools) {
			if err := emit(cosyDelta(cosyPart{ToolCalls: tools}, "", nil)); err != nil {
				return err
			}
		}
		if finish == "" || finish == "stop" {
			finish = "tool_calls"
		}
		return emit(cosyDelta(cosyPart{}, finish, nil))
	}
	return emit(cosyDelta(cosyPart{Content: buf}, finish, nil))
}

// passthroughContent forwards a frame once upstream has spoken structured
// tools. The original payload is preferred when the frame carries no text of
// its own so unknown choice/usage members survive the passthrough.
func (t *toolTagRecovery) passthroughContent(frame upstreamFrame, payload cosyPayload, emit func(cosyPayload) error) error {
	if frame.content == "" && frame.reasoning == "" && frame.finish == "" && len(frame.usage) == 0 {
		return nil
	}
	if frame.content == "" && frame.reasoning == "" {
		return emit(payload)
	}
	return emit(cosyDelta(cosyPart{Content: frame.content, ReasoningContent: frame.reasoning}, frame.finish, frame.usage))
}
