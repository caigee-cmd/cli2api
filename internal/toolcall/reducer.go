package toolcall

import (
	"fmt"
	"sort"
	"strings"
)

// ChatToolDelta is one OpenAI Chat Completions tool_calls fragment.
type ChatToolDelta struct {
	Index     *int
	ID        string
	Type      string
	Name      string
	Arguments string
}

// ChatDelta is the subset of one Chat Completions chunk the reducer needs.
type ChatDelta struct {
	Content      string
	Reasoning    string
	ToolCalls    []ChatToolDelta
	FinishReason string
}

// Reducer assembles one upstream turn into stable tool calls. Identity is the
// provider call ID; index is only an auxiliary key scoped to this stream.
type Reducer struct {
	request Request

	calls   map[string]*Call
	byIndex map[int]string
	order   []string
	next    int

	lastIndex int
	text      strings.Builder
	reasoning strings.Builder

	finishReason string
	terminal     string
	sealed       bool
	err          error
}

func NewReducer(request Request) *Reducer {
	return &Reducer{
		request:   request,
		calls:     make(map[string]*Call),
		byIndex:   make(map[int]string),
		lastIndex: -1,
		next:      1,
	}
}

func (r *Reducer) Text() string      { return r.text.String() }
func (r *Reducer) Reasoning() string { return r.reasoning.String() }
func (r *Reducer) FinishReason() string {
	return r.finishReason
}

func (r *Reducer) Err() error { return r.err }

// Absorb consumes one chunk. It returns renderer events for text, reasoning,
// call start and argument fragments. Error events are terminal.
func (r *Reducer) Absorb(delta ChatDelta) ([]Event, error) {
	if r.sealed {
		return nil, fmt.Errorf("tool stream already sealed")
	}
	if r.err != nil {
		return nil, r.err
	}
	events := make([]Event, 0, 4)
	if delta.Reasoning != "" {
		r.reasoning.WriteString(delta.Reasoning)
		events = append(events, Event{Kind: EventReasoningDelta, Text: delta.Reasoning})
	}
	if delta.Content != "" {
		r.text.WriteString(delta.Content)
		events = append(events, Event{Kind: EventTextDelta, Text: delta.Content})
	}
	for position := range delta.ToolCalls {
		fragment := delta.ToolCalls[position]
		call, started, err := r.resolveCall(fragment, position)
		if err != nil {
			r.err = err
			return events, err
		}
		if started {
			snapshot := *call
			events = append(events, Event{Kind: EventCallStarted, Call: &snapshot})
		}
		if fragment.ID != "" {
			call.ProviderID = fragment.ID
			call.InternalID = fragment.ID
		}
		if fragment.Name != "" {
			if call.Name != "" && call.Name != fragment.Name {
				r.invalidate(call, fmt.Sprintf("tool call id %q changed name from %q to %q", call.InternalID, call.Name, fragment.Name))
			} else {
				call.Name = fragment.Name
			}
		}
		if fragment.Arguments != "" {
			call.ArgumentsRaw = mergeArgumentFragment(call.ArgumentsRaw, fragment.Arguments)
			snapshot := *call
			events = append(events, Event{Kind: EventCallArguments, Call: &snapshot})
		}
	}
	if delta.FinishReason != "" {
		r.finishReason = delta.FinishReason
		for _, id := range r.order {
			// A call that fails final validation is reported by Finish; the
			// chunk itself is still absorbed so renderers can see partial state.
			_ = r.seal(r.calls[id])
		}
		r.sealed = true
	}
	return events, nil
}

// Finish seals the turn. terminal is done, eof, error, canceled or empty.
func (r *Reducer) Finish(terminal string) (TurnResult, error) {
	if terminal == "" {
		terminal = r.terminal
	}
	if terminal == "" {
		terminal = "eof"
	}
	if !r.sealed {
		for _, id := range r.order {
			if err := r.seal(r.calls[id]); err != nil {
				r.err = err
			}
		}
		r.sealed = true
	}
	result := TurnResult{
		Protocol:         r.request.Protocol,
		Text:             r.text.String(),
		Reasoning:        r.reasoning.String(),
		FinishReason:     r.finishReason,
		UpstreamTerminal: terminal,
	}
	for _, id := range r.order {
		result.Calls = append(result.Calls, *r.calls[id])
	}
	for index := range result.Calls {
		if result.Calls[index].Status == CallInvalid || result.Calls[index].Status == CallFailed || result.Calls[index].Status == CallTruncated {
			if result.Calls[index].Status == CallTruncated {
				result.Status = TurnTruncated
			} else {
				result.Status = TurnInvalid
			}
			result.Error = result.Calls[index].Error
			return result, fmt.Errorf("%s", result.Error)
		}
	}
	if r.err != nil {
		result.Status = TurnInvalid
		result.Error = r.err.Error()
		return result, r.err
	}
	if strings.EqualFold(strings.TrimSpace(r.finishReason), "length") {
		result.Status = TurnTruncated
		result.Error = "upstream response finished with length"
		return result, nil
	}
	if terminal == "error" {
		result.Status = TurnFailed
		result.Error = "upstream stream failed"
		return result, fmt.Errorf("%s", result.Error)
	}
	if terminal == "canceled" {
		result.Status = TurnCanceled
		result.Error = "request canceled"
		return result, fmt.Errorf("%s", result.Error)
	}
	if terminal != "done" {
		result.Status = TurnTruncated
		result.Error = "upstream ended without a terminal frame"
		return result, fmt.Errorf("%s", result.Error)
	}
	result.Diagnostics = append(append([]string(nil), r.request.Diagnostics...), r.choiceDiagnostics(result)...)
	if strings.EqualFold(strings.TrimSpace(r.finishReason), "tool_calls") && len(result.Calls) == 0 {
		result.Status = TurnInvalid
		result.Error = "finish_reason tool_calls without a tool call"
		return result, fmt.Errorf("%s", result.Error)
	}
	if len(result.Calls) > 0 {
		result.Status = TurnToolCalls
	} else {
		result.Status = TurnCompleted
	}
	return result, nil
}

// choiceDiagnostics records request-contract violations the upstream turn
// produced. They are non-fatal: the client owns the tool executor and can
// return a recoverable tool_result, so the proxy forwards the turn instead of
// aborting it or cooling the account.
func (r *Reducer) choiceDiagnostics(result TurnResult) []string {
	var notes []string
	choice := r.request.Choice
	switch choice.Mode {
	case ChoiceNone:
		if len(result.Calls) > 0 {
			notes = append(notes, fmt.Sprintf("tool_choice none was violated: model called %d tool(s)", len(result.Calls)))
		}
	case ChoiceRequired:
		if len(result.Calls) == 0 {
			notes = append(notes, "tool_choice required was violated: model returned no tool call")
		}
	case ChoiceNamed:
		if len(result.Calls) == 0 {
			notes = append(notes, fmt.Sprintf("tool_choice %q was violated: model returned no tool call", choice.Name))
		}
		for _, call := range result.Calls {
			if call.Name != choice.Name {
				notes = append(notes, fmt.Sprintf("tool_choice %q was violated: model called %q", choice.Name, call.Name))
			}
		}
	}
	if r.request.Policy.MaxCalls > 0 && len(result.Calls) > r.request.Policy.MaxCalls {
		notes = append(notes, fmt.Sprintf("tool call limit exceeded: %d > %d", len(result.Calls), r.request.Policy.MaxCalls))
	}
	if r.request.Policy.Parallel != nil && !*r.request.Policy.Parallel && len(result.Calls) > 1 {
		notes = append(notes, fmt.Sprintf("parallel tool calls disabled: model returned %d calls", len(result.Calls)))
	}
	return notes
}

func (r *Reducer) resolveCall(fragment ChatToolDelta, position int) (*Call, bool, error) {
	index := -1
	if fragment.Index != nil {
		index = *fragment.Index
	}
	if fragment.ID != "" {
		if call, ok := r.calls[fragment.ID]; ok {
			if index >= 0 {
				r.bindIndex(index, call.InternalID)
			}
			return call, false, nil
		}
		if index >= 0 {
			if existingID := r.byIndex[index]; existingID != "" {
				existing := r.calls[existingID]
				if existing != nil {
					if existing.ProviderID == "" {
						delete(r.calls, existing.InternalID)
						for orderIndex := range r.order {
							if r.order[orderIndex] == existing.InternalID {
								r.order[orderIndex] = fragment.ID
								break
							}
						}
						existing.InternalID = fragment.ID
						existing.ProviderID = fragment.ID
						r.calls[fragment.ID] = existing
						r.byIndex[index] = fragment.ID
						return existing, false, nil
					}
					if existing.ProviderID != fragment.ID {
						if err := r.seal(existing); err != nil {
							return nil, false, err
						}
						delete(r.byIndex, index)
					}
				}
			}
		}
		call := r.newCall(fragment, index)
		return call, true, nil
	}
	if index >= 0 {
		if existingID := r.byIndex[index]; existingID != "" {
			call := r.calls[existingID]
			if call != nil && !call.Sealed {
				r.lastIndex = index
				return call, false, nil
			}
			// Index reuse after a sealed call starts a new call.
			delete(r.byIndex, index)
		}
		if fragment.Name != "" || r.lastIndex == index || r.lastIndex < 0 {
			call := r.newCall(fragment, index)
			return call, true, nil
		}
		call := r.newCall(fragment, index)
		return call, true, nil
	}
	if fragment.Name != "" {
		call := r.newCall(fragment, index)
		return call, true, nil
	}
	// A nameless fragment without an index belongs to the most recent open
	// call; if there is none, create a placeholder that will fail at seal time.
	if len(r.order) > 0 {
		call := r.calls[r.order[len(r.order)-1]]
		if call != nil && !call.Sealed {
			return call, false, nil
		}
	}
	call := r.newCall(fragment, position)
	return call, true, nil
}

func (r *Reducer) newCall(fragment ChatToolDelta, index int) *Call {
	id := fragment.ID
	if id == "" {
		id = fmt.Sprintf("local_%d", r.next)
		r.next++
	}
	call := &Call{
		Index:      index,
		InternalID: id,
		ProviderID: fragment.ID,
		Name:       strings.TrimSpace(fragment.Name),
		Status:     CallStarted,
	}
	r.calls[id] = call
	r.order = append(r.order, id)
	r.lastIndex = index
	if index >= 0 {
		r.bindIndex(index, id)
	}
	return call
}

func (r *Reducer) bindIndex(index int, id string) {
	if index < 0 {
		return
	}
	if existing := r.byIndex[index]; existing != "" && existing != id {
		// The provider reused the index for a new call; the new call wins.
		if call := r.calls[existing]; call != nil {
			_ = r.seal(call)
		}
	}
	r.byIndex[index] = id
}

func (r *Reducer) seal(call *Call) error {
	if call == nil || call.Sealed {
		return nil
	}
	if call.Status == CallInvalid {
		return fmt.Errorf("%s", call.Error)
	}
	call.Sealed = true
	if strings.TrimSpace(call.Name) == "" {
		call.Status = CallInvalid
		call.Error = fmt.Sprintf("tool call %q has no name", call.InternalID)
		return fmt.Errorf("%s", call.Error)
	}
	spec, resolved := r.request.SpecByName(call.Name)
	switch {
	case len(r.request.Specs) == 0:
		call.Note = fmt.Sprintf("tool %q was returned without a declared tool", call.Name)
	case !resolved:
		call.Note = fmt.Sprintf("tool %q is not declared", call.Name)
	default:
		call.Namespace = spec.Namespace
		call.OriginalName = spec.OriginalName
	}
	normalized, value, repaired, err := decodeArguments(call.ArgumentsRaw, r.request.Policy.Repair)
	if err != nil {
		call.Status = CallInvalid
		call.Error = fmt.Sprintf("tool %q %s", call.Name, err.Error())
		return err
	}
	call.Arguments = normalized
	call.Repaired = repaired
	if resolved {
		if schemaErr := MatchSpecSchema(spec, value); schemaErr != nil {
			call.Note = fmt.Sprintf("tool %q arguments do not match schema: %s", call.Name, schemaErr)
		}
	}
	call.Status = CallCompleted
	return nil
}

func (r *Reducer) invalidate(call *Call, reason string) {
	if call == nil {
		return
	}
	if call.Status == CallCompleted || call.Status == CallInvalid {
		return
	}
	call.Status = CallInvalid
	call.Error = reason
}

func mergeArgumentFragment(base, fragment string) string {
	if fragment == "" {
		return base
	}
	if base == "" {
		return fragment
	}
	// Some upstreams resend the full buffer on every chunk.
	if len(fragment) > len(base) && strings.HasPrefix(fragment, base) {
		return fragment
	}
	if len(fragment) >= 8 && strings.HasSuffix(base, fragment) {
		return base
	}
	return base + fragment
}

// Calls returns a copy in protocol order.
func (r *Reducer) Calls() []Call {
	calls := make([]Call, 0, len(r.order))
	for _, id := range r.order {
		if call := r.calls[id]; call != nil {
			calls = append(calls, *call)
		}
	}
	return calls
}

// OrderedIndexes returns the canonical call order as indexes for renderers
// that still address calls by their original protocol index.
func (r *Reducer) OrderedIndexes() []int {
	indexes := make([]int, 0, len(r.order))
	for _, id := range r.order {
		if call := r.calls[id]; call != nil && call.Index >= 0 {
			indexes = append(indexes, call.Index)
		}
	}
	sort.Ints(indexes)
	return indexes
}
