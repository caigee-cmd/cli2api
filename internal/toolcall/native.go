package toolcall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
)

// NativeLimits bounds the native Responses tool suffix that may be retained
// before it is validated. Every limit is checked before bytes are appended or
// copied, and the same limits are used by buffered and terminal-only turns.
type NativeLimits struct {
	MaxFrames        int
	MaxBufferedBytes int
	MaxArgumentBytes int
	MaxCalls         int
	MaxJSONDepth     int
}

func DefaultNativeLimits() NativeLimits {
	return NativeLimits{
		MaxFrames:        8192,
		MaxBufferedBytes: 8 << 20,
		MaxArgumentBytes: 1 << 20,
		MaxCalls:         128,
		MaxJSONDepth:     64,
	}
}

// NativeCall is one client-executed call after the visible stream and the
// terminal snapshot have been reconciled.
type NativeCall struct {
	OutputIndex *int
	ItemID      string
	CallID      string
	Type        string
	Name        string
	Namespace   string
	Arguments   string
	Input       string
	Custom      bool
	// Note carries a non-fatal contract diagnostic for an otherwise deliverable
	// call (undeclared name, schema or declaration/type mismatch).
	Note string
}

// NativeDelivery is the immutable plan a native relay may write. It exists
// only after the stream calls and terminal snapshot have been reconciled.
type NativeDelivery struct {
	Calls       []NativeCall
	Diagnostics []string
}

type nativeCall struct {
	key         string
	itemID      string
	callID      string
	outputIndex *int
	itemType    string
	name        string
	namespace   string
	arguments   string
	input       string
	completed   bool
	done        map[string]nativeSnapshot
	terminal    *nativeTerminalCall
	// deltaArgs / deltaInput are the exact concatenation of argument/input
	// delta frames seen so far. A completion frame (arguments.done,
	// output_item.done) must agree with this accumulated value; it may not
	// silently replace the bytes the client was already going to receive.
	deltaArgs  string
	deltaInput string
	sawDelta   bool
	note       string
}

type nativeSnapshot struct {
	call      *nativeCall
	kind      string
	arguments string
	input     string
}

type nativeEvent struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Namespace   string          `json:"namespace"`
	ItemID      string          `json:"item_id"`
	CallID      string          `json:"call_id"`
	OutputIndex *int            `json:"output_index"`
	Delta       string          `json:"delta"`
	Arguments   json.RawMessage `json:"arguments"`
	Input       json.RawMessage `json:"input"`
	Item        *nativeItem     `json:"item"`
	Response    json.RawMessage `json:"response"`
}

type nativeItem struct {
	ID        string          `json:"id"`
	CallID    string          `json:"call_id"`
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Namespace string          `json:"namespace"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
}

type nativeResponse struct {
	ID     string       `json:"id"`
	Status string       `json:"status"`
	Output []nativeItem `json:"output"`
}

type nativeTerminalCall struct {
	itemID      string
	callID      string
	outputIndex int
	itemType    string
	name        string
	namespace   string
	arguments   string
	input       string
	spec        Spec
	note        string
}

// NativeTurn is the single native Responses tool-round validator. It keeps
// independent output-index, output-item, and call-ID indexes and refuses to
// merge two already established calls through a late identity.
type NativeTurn struct {
	request     Request
	limits      NativeLimits
	responseID  string
	started     bool
	frameCount  int
	bufferBytes int
	calls       map[string]*nativeCall
	aliases     map[string]string
	order       []string
	snapshots   []nativeSnapshot
	finished    bool
	delivery    *NativeDelivery
	terminalErr error
}

func NewNativeTurn(request Request, limits ...NativeLimits) *NativeTurn {
	limit := DefaultNativeLimits()
	if len(limits) > 0 {
		limit = limits[0]
	}
	if limit.MaxFrames <= 0 {
		limit.MaxFrames = DefaultNativeLimits().MaxFrames
	}
	if limit.MaxBufferedBytes <= 0 {
		limit.MaxBufferedBytes = DefaultNativeLimits().MaxBufferedBytes
	}
	if limit.MaxArgumentBytes <= 0 {
		limit.MaxArgumentBytes = DefaultNativeLimits().MaxArgumentBytes
	}
	if limit.MaxCalls <= 0 {
		limit.MaxCalls = DefaultNativeLimits().MaxCalls
	}
	if limit.MaxJSONDepth <= 0 {
		limit.MaxJSONDepth = DefaultNativeLimits().MaxJSONDepth
	}
	return &NativeTurn{
		request: request, limits: limit,
		calls: make(map[string]*nativeCall), aliases: make(map[string]string),
	}
}

// Observe consumes one SSE JSON payload. eventName is the SSE event name when
// present; a payload whose JSON type conflicts with it is rejected. A response
// object embedded in any non-terminal event is inspected too, so a tool item
// cannot bypass reconciliation by arriving inside a control frame.
func (t *NativeTurn) Observe(eventName string, data []byte) error {
	if t.finished {
		return fmt.Errorf("native tool turn is already finished")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "[DONE]" {
		return nil
	}
	var event nativeEvent
	if err := json.Unmarshal(trimmed, &event); err != nil {
		return fmt.Errorf("native event is not valid JSON: %w", err)
	}
	if event.Type == "" {
		event.Type = strings.TrimSpace(eventName)
	}
	if event.Type == "" {
		return nil
	}
	if eventName = strings.TrimSpace(eventName); eventName != "" && eventName != event.Type {
		return fmt.Errorf("native SSE event %q conflicts with payload type %q", eventName, event.Type)
	}
	if t.started || nativeEventHasToolSignal(event) {
		t.started = true
		if t.frameCount+1 > t.limits.MaxFrames {
			return fmt.Errorf("native SSE frame count exceeds %d", t.limits.MaxFrames)
		}
		if t.bufferBytes+len(data) > t.limits.MaxBufferedBytes {
			return fmt.Errorf("native buffered bytes exceed %d", t.limits.MaxBufferedBytes)
		}
		t.frameCount++
		t.bufferBytes += len(data)
	}
	if len(event.Response) > 0 && !nativeTerminalEventType(event.Type) {
		if err := t.observeResponseEnvelope(event.Response); err != nil {
			return err
		}
	}
	switch event.Type {
	case "response.output_item.added", "response.output_item.done":
		if event.Item == nil {
			return nil
		}
		return t.observeItem(*event.Item, event.OutputIndex, event.Type == "response.output_item.done")
	case "response.function_call_arguments.delta":
		name, namespace := eventArgumentIdentity(event)
		itemID, callID := eventArgumentIDs(event)
		return t.observeArgumentsDelta(itemID, callID, event.OutputIndex, name, namespace, event.Delta, false)
	case "response.function_call_arguments.done":
		name, namespace := eventArgumentIdentity(event)
		itemID, callID := eventArgumentIDs(event)
		raw := event.Arguments
		if len(bytes.TrimSpace(raw)) == 0 && event.Item != nil {
			raw = event.Item.Arguments
		}
		return t.observeArgumentsDone(itemID, callID, event.OutputIndex, name, namespace, raw, false)
	case "response.custom_tool_call_input.delta":
		name, namespace := eventArgumentIdentity(event)
		itemID, callID := eventArgumentIDs(event)
		return t.observeArgumentsDelta(itemID, callID, event.OutputIndex, name, namespace, event.Delta, true)
	case "response.custom_tool_call_input.done":
		name, namespace := eventArgumentIdentity(event)
		itemID, callID := eventArgumentIDs(event)
		raw := event.Input
		if len(bytes.TrimSpace(raw)) == 0 && event.Item != nil {
			raw = event.Item.Input
		}
		return t.observeArgumentsDone(itemID, callID, event.OutputIndex, name, namespace, raw, true)
	}
	return nil
}

func eventArgumentIDs(event nativeEvent) (string, string) {
	itemID, callID := event.ItemID, event.CallID
	if event.Item != nil {
		if itemID == "" {
			itemID = event.Item.ID
		}
		if callID == "" {
			callID = event.Item.CallID
		}
	}
	return itemID, callID
}

func eventArgumentIdentity(event nativeEvent) (string, string) {
	name, namespace := event.Name, event.Namespace
	if event.Item != nil {
		if name == "" {
			name = event.Item.Name
		}
		if namespace == "" {
			namespace = event.Item.Namespace
		}
	}
	return name, namespace
}

func nativeTerminalEventType(kind string) bool {
	switch kind {
	case "response.completed", "response.incomplete", "response.failed", "error":
		return true
	}
	return false
}

func (t *NativeTurn) observeResponseEnvelope(raw json.RawMessage) error {
	var response nativeResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return fmt.Errorf("native response envelope is invalid: %w", err)
	}
	if response.ID != "" {
		if t.responseID != "" && t.responseID != response.ID {
			return fmt.Errorf("native response id changed from %q to %q", t.responseID, response.ID)
		}
		t.responseID = response.ID
	}
	for index := range response.Output {
		item := response.Output[index]
		if !nativeKnownItemType(item.Type) {
			return fmt.Errorf("native response carries unsupported item type %q", item.Type)
		}
		if item.Type != "function_call" && item.Type != "custom_tool_call" {
			continue
		}
		itemIndex := index
		completed := false
		if item.Type == "function_call" {
			arguments, hasArguments, err := nativeRawString(item.Arguments, false)
			if err != nil {
				return err
			}
			completed = hasArguments && strings.TrimSpace(arguments) != ""
		} else {
			input, hasInput, err := nativeRawInput(item.Input)
			if err != nil {
				return err
			}
			completed = hasInput && input != ""
		}
		if err := t.observeItem(item, &itemIndex, completed); err != nil {
			return err
		}
	}
	return nil
}

func (t *NativeTurn) observeItem(item nativeItem, outputIndex *int, completed bool) error {
	if !nativeKnownItemType(item.Type) {
		return fmt.Errorf("native response carries unsupported item type %q", item.Type)
	}
	if item.Type != "function_call" && item.Type != "custom_tool_call" {
		return nil
	}
	call, err := t.resolve(item.ID, item.CallID, outputIndex)
	if err != nil {
		return err
	}
	if err := call.mergeIdentity(item.ID, item.CallID, outputIndex); err != nil {
		return err
	}
	if err := call.mergeName("", item.Namespace, item.Type); err != nil {
		return err
	}
	if err := t.mergeEventName(call, item.Name, item.Namespace, item.Type == "custom_tool_call"); err != nil {
		return err
	}
	arguments, hasArguments, err := nativeRawString(item.Arguments, false)
	if err != nil {
		return err
	}
	input, hasInput, err := nativeRawInput(item.Input)
	if err != nil {
		return err
	}
	// Check argument/input size and the accumulated delta on every item frame,
	// not only on delta/done events. An oversized or contradictory item frame is
	// permanently fatal for this call: a later same-identity frame with smaller
	// valid arguments must not be allowed to rewrite it into a successful turn.
	if len([]byte(arguments)) > t.limits.MaxArgumentBytes || len([]byte(input)) > t.limits.MaxArgumentBytes {
		return fmt.Errorf("native tool call %q arguments exceed the limit", call.name)
	}
	if hasArguments && call.sawDelta && call.deltaArgs != arguments {
		return fmt.Errorf("native tool call %q item arguments differ from the accumulated deltas", call.name)
	}
	if hasInput && call.sawDelta && call.deltaInput != input {
		return fmt.Errorf("native tool call %q item input differs from the accumulated deltas", call.name)
	}
	if completed {
		if item.Type == "function_call" {
			if !hasArguments {
				return fmt.Errorf("native tool call %q completed without arguments", call.name)
			}
		} else if !hasInput {
			return fmt.Errorf("native custom tool call %q completed without input", call.name)
		}
		if err := t.validateSnapshotValues(call, string(item.Type), arguments, input, item.Type == "function_call"); err != nil {
			return err
		}
		return t.addSnapshot(call, string(item.Type), arguments, input)
	}
	if hasArguments {
		call.arguments = arguments
	}
	if hasInput {
		call.input = input
	}
	return nil
}

func (t *NativeTurn) observeArgumentsDelta(itemID, callID string, outputIndex *int, name, namespace, delta string, custom bool) error {
	call, err := t.resolve(itemID, callID, outputIndex)
	if err != nil {
		return err
	}
	if err := call.mergeIdentity(itemID, callID, outputIndex); err != nil {
		return err
	}
	if err := t.mergeEventName(call, name, namespace, custom); err != nil {
		return err
	}
	if call.completed {
		return fmt.Errorf("native tool call %q received a delta after completion", call.name)
	}
	if len([]byte(delta)) > t.limits.MaxArgumentBytes {
		return fmt.Errorf("native tool call %q arguments exceed the limit", call.name)
	}
	if custom {
		if len([]byte(delta)) > t.limits.MaxArgumentBytes || len([]byte(call.deltaInput))+len([]byte(delta)) > t.limits.MaxArgumentBytes {
			return fmt.Errorf("native custom tool call %q input exceeds the limit", call.name)
		}
		if call.itemType != "" && call.itemType != "custom_tool_call" {
			return fmt.Errorf("native tool call %q changed type from %q to custom_tool_call", call.name, call.itemType)
		}
		call.itemType = "custom_tool_call"
		call.sawDelta = true
		call.deltaInput += delta
		call.input += delta
		return nil
	}
	if len([]byte(delta)) > t.limits.MaxArgumentBytes || len([]byte(call.deltaArgs))+len([]byte(delta)) > t.limits.MaxArgumentBytes {
		return fmt.Errorf("native tool call %q arguments exceed the limit", call.name)
	}
	if call.itemType != "" && call.itemType != "function_call" {
		return fmt.Errorf("native tool call %q changed type from %q to function_call", call.name, call.itemType)
	}
	call.itemType = "function_call"
	call.sawDelta = true
	call.deltaArgs += delta
	call.arguments += delta
	return nil
}

func (t *NativeTurn) observeArgumentsDone(itemID, callID string, outputIndex *int, name, namespace string, raw json.RawMessage, custom bool) error {
	call, err := t.resolve(itemID, callID, outputIndex)
	if err != nil {
		return err
	}
	if err := call.mergeIdentity(itemID, callID, outputIndex); err != nil {
		return err
	}
	if err := t.mergeEventName(call, name, namespace, custom); err != nil {
		return err
	}
	itemType := "function_call"
	if custom {
		itemType = "custom_tool_call"
	}
	if call.itemType != "" && call.itemType != itemType {
		return fmt.Errorf("native tool call %q changed type from %q to %q", call.name, call.itemType, itemType)
	}
	call.itemType = itemType
	if custom {
		input, hasInput, err := nativeRawInput(raw)
		if err != nil {
			return err
		}
		if !hasInput {
			return fmt.Errorf("native custom tool call %q completed without input", call.name)
		}
		if len([]byte(input)) > t.limits.MaxArgumentBytes {
			return fmt.Errorf("native custom tool call %q input exceeds the limit", call.name)
		}
		if call.sawDelta && call.deltaInput != input {
			return fmt.Errorf("native custom tool call %q completion input differs from the accumulated deltas", call.name)
		}
		if err := t.validateSnapshotValues(call, itemType, "", input, false); err != nil {
			return err
		}
		return t.addSnapshot(call, "custom_tool_call_input.done", "", input)
	}
	text, hasArguments, err := nativeRawString(raw, true)
	if err != nil {
		return err
	}
	if !hasArguments {
		return fmt.Errorf("native tool call %q completed without arguments", call.name)
	}
	if len([]byte(text)) > t.limits.MaxArgumentBytes {
		return fmt.Errorf("native tool call %q arguments exceed the limit", call.name)
	}
	if call.sawDelta && !semanticJSONEqual(call.deltaArgs, text) {
		return fmt.Errorf("native tool call %q completion arguments differ from the accumulated deltas", call.name)
	}
	if err := t.validateSnapshotValues(call, itemType, text, "", true); err != nil {
		return err
	}
	return t.addSnapshot(call, "function_call_arguments.done", text, "")
}

func (t *NativeTurn) addSnapshot(call *nativeCall, kind, arguments, input string) error {
	if len([]byte(arguments)) > t.limits.MaxArgumentBytes {
		return fmt.Errorf("native tool call %q completed arguments exceed the limit", call.name)
	}
	if len([]byte(input)) > t.limits.MaxArgumentBytes {
		return fmt.Errorf("native custom tool call %q completed input exceeds the limit", call.name)
	}
	if call.completed && call.done == nil {
		return fmt.Errorf("native tool call %q has inconsistent completion state", call.name)
	}
	if call.done == nil {
		call.done = make(map[string]nativeSnapshot)
	}
	if previous, exists := call.done[kind]; exists {
		if !snapshotEqual(previous, nativeSnapshot{call: call, kind: kind, arguments: arguments, input: input}) {
			return fmt.Errorf("native tool call %q repeated completion with different content", call.name)
		}
		return nil
	}
	snapshot := nativeSnapshot{call: call, kind: kind, arguments: arguments, input: input}
	if strings.Contains(kind, "custom") {
		call.input = input
	} else {
		call.arguments = arguments
	}
	call.done[kind] = snapshot
	call.completed = true
	t.snapshots = append(t.snapshots, snapshot)
	return nil
}

func (t *NativeTurn) validateSnapshotValues(call *nativeCall, itemType, arguments, input string, function bool) error {
	if function {
		if err := validateStrictJSONObject(arguments, t.limits.MaxJSONDepth); err != nil {
			return fmt.Errorf("native tool call %q arguments are invalid: %w", call.name, err)
		}
	} else if len(bytes.TrimSpace([]byte(call.name))) == 0 {
		// A custom completion can arrive before the item name is bound. The
		// terminal response is the authority for its identity and declaration,
		// and Finish rejects the turn if no such call exists.
		return nil
	}
	if len(bytes.TrimSpace([]byte(call.name))) > 0 {
		spec, note, err := resolveNativeSpec(t.request, call.name, call.namespace, itemType)
		if err != nil {
			return err
		}
		if note != "" {
			call.note = firstNote(call.note, note)
		}
		if function {
			if spec.Name != "" && spec.Custom {
				call.note = firstNote(call.note, fmt.Sprintf("native tool call %q is declared as custom but arrived as function_call", call.name))
			}
			value, err := parseStrictJSONObject(arguments, t.limits.MaxJSONDepth)
			if err != nil {
				return err
			}
			if spec.Name != "" {
				if schemaErr := validateNativeSpecValue(spec, value); schemaErr != nil {
					call.note = firstNote(call.note, schemaErr.Error())
				}
			}
		} else if spec.Name != "" && !spec.Custom {
			call.note = firstNote(call.note, fmt.Sprintf("native tool call %q is declared as function but arrived as custom_tool_call", call.name))
		}
	}
	return nil
}

func (t *NativeTurn) resolve(itemID, callID string, outputIndex *int) (*nativeCall, error) {
	if t.calls == nil {
		t.calls = make(map[string]*nativeCall)
		t.aliases = make(map[string]string)
	}
	var matched []string
	for _, alias := range nativeAliases(itemID, callID, outputIndex) {
		if key, ok := t.aliases[alias]; ok && !containsString(matched, key) {
			matched = append(matched, key)
		}
	}
	if len(matched) > 1 {
		return nil, fmt.Errorf("native tool identities point to different calls: %s", strings.Join(matched, ", "))
	}
	if len(matched) == 1 {
		return t.calls[matched[0]], nil
	}
	key := "item:" + itemID
	if itemID == "" {
		key = "call:" + callID
	}
	if itemID == "" && callID == "" && outputIndex != nil {
		key = "index:" + strconv.Itoa(*outputIndex)
	}
	if key == "item:" || key == "call:" {
		return nil, fmt.Errorf("native tool event has no stable identity")
	}
	if _, exists := t.calls[key]; exists {
		return nil, fmt.Errorf("native tool identity %q was reused", key)
	}
	call := &nativeCall{key: key, done: make(map[string]nativeSnapshot)}
	t.calls[key] = call
	t.order = append(t.order, key)
	for _, alias := range nativeAliases(itemID, callID, outputIndex) {
		if existing, ok := t.aliases[alias]; ok && existing != key {
			return nil, fmt.Errorf("native tool identity %q is already bound to another call", alias)
		}
		t.aliases[alias] = key
	}
	if len(t.order) > t.limits.MaxCalls {
		return nil, fmt.Errorf("native tool call count exceeds %d", t.limits.MaxCalls)
	}
	return call, nil
}

func (c *nativeCall) mergeIdentity(itemID, callID string, outputIndex *int) error {
	if itemID != "" {
		if c.itemID != "" && c.itemID != itemID {
			return fmt.Errorf("native tool call item id changed from %q to %q", c.itemID, itemID)
		}
		c.itemID = itemID
	}
	if callID != "" {
		if c.callID != "" && c.callID != callID {
			return fmt.Errorf("native tool call id changed from %q to %q", c.callID, callID)
		}
		c.callID = callID
	}
	if outputIndex != nil {
		if c.outputIndex != nil && *c.outputIndex != *outputIndex {
			return fmt.Errorf("native tool call %q moved output index from %d to %d", c.name, *c.outputIndex, *outputIndex)
		}
		c.outputIndex = outputIndex
	}
	return nil
}

func (c *nativeCall) mergeName(name, namespace, itemType string) error {
	if itemType != "" {
		if c.itemType != "" && c.itemType != itemType {
			return fmt.Errorf("native tool call changed type from %q to %q", c.itemType, itemType)
		}
		c.itemType = itemType
	}
	if name != "" {
		if c.name != "" && c.name != name {
			return fmt.Errorf("native tool call changed name from %q to %q", c.name, name)
		}
		c.name = name
	}
	if namespace != "" {
		if c.namespace != "" && c.namespace != namespace {
			return fmt.Errorf("native tool call changed namespace from %q to %q", c.namespace, namespace)
		}
		c.namespace = namespace
	}
	return nil
}

// mergeEventName binds a name carried by an argument event. Argument events
// often arrive after an added item and may spell the same declared tool either
// as its flattened wire name or as namespace + original name; that alias is
// legal. A different declared tool is an identity conflict and must fail.
func (t *NativeTurn) mergeEventName(call *nativeCall, name, namespace string, custom bool) error {
	name = strings.TrimSpace(name)
	namespace = strings.TrimSpace(namespace)
	itemType := "function_call"
	if custom {
		itemType = "custom_tool_call"
	}
	if namespace != "" {
		if call.namespace != "" && call.namespace != namespace {
			return fmt.Errorf("native tool call changed namespace from %q to %q", call.namespace, namespace)
		}
		call.namespace = namespace
	}
	if name == "" {
		return nil
	}
	if call.name == "" {
		call.name = name
		return nil
	}
	if call.name == name {
		return nil
	}
	streamSpec, streamNote, streamErr := resolveNativeSpec(t.request, call.name, call.namespace, itemType)
	eventSpec, eventNote, eventErr := resolveNativeSpec(t.request, name, namespace, itemType)
	if streamErr != nil || eventErr != nil {
		return nil
	}
	if streamSpec.Name != "" && eventSpec.Name != "" && streamSpec.Name != eventSpec.Name {
		return fmt.Errorf("native tool call changed name from %q to %q", call.name, name)
	}
	if streamSpec.Name != "" {
		call.name = streamSpec.Name
	} else {
		call.note = firstNote(call.note, firstNote(streamNote, eventNote))
	}
	return nil
}

func snapshotEqual(a, b nativeSnapshot) bool {
	if strings.Contains(a.kind, "custom") {
		return a.input == b.input
	}
	return semanticJSONEqual(a.arguments, b.arguments)
}

func nativeAliases(itemID, callID string, outputIndex *int) []string {
	aliases := make([]string, 0, 3)
	if itemID != "" {
		aliases = append(aliases, "item:"+itemID)
	}
	if callID != "" {
		aliases = append(aliases, "call:"+callID)
	}
	if outputIndex != nil {
		aliases = append(aliases, "index:"+strconv.Itoa(*outputIndex))
	}
	return aliases
}

func nativeKnownItemType(kind string) bool {
	switch kind {
	case "", "message", "reasoning", "function_call", "custom_tool_call",
		"mcp_call", "local_shell_call", "web_search_call", "file_search_call",
		"code_interpreter_call", "image_generation_call":
		return true
	}
	return false
}

func nativeEventHasToolSignal(event nativeEvent) bool {
	switch event.Type {
	case "response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.custom_tool_call_input.delta",
		"response.custom_tool_call_input.done":
		return true
	}
	if strings.Contains(event.Type, "mcp_call") {
		return true
	}
	if event.Item != nil && (event.Item.Type == "function_call" || event.Item.Type == "custom_tool_call" ||
		event.Item.Type == "local_shell_call" || strings.HasSuffix(event.Item.Type, "_call")) {
		return true
	}
	if len(event.Response) > 0 {
		var response nativeResponse
		if json.Unmarshal(event.Response, &response) == nil {
			for _, item := range response.Output {
				if item.Type == "function_call" || item.Type == "custom_tool_call" ||
					item.Type == "local_shell_call" || strings.HasSuffix(item.Type, "_call") {
					return true
				}
			}
		}
	}
	return false
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func nativeRawString(raw json.RawMessage, required bool) (string, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		if required {
			return "", false, fmt.Errorf("string field is missing")
		}
		return "", false, nil
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", true, fmt.Errorf("string field is not a string: %w", err)
	}
	return value, true, nil
}

func nativeRawInput(raw json.RawMessage) (string, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "", false, nil
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", true, fmt.Errorf("input field is not a string: %w", err)
	}
	return value, true, nil
}

func validateNativeSpecValue(spec Spec, value map[string]any) error {
	if len(spec.Parameters) > 0 && string(spec.Parameters) != "null" {
		var schema any
		if err := json.Unmarshal(spec.Parameters, &schema); err != nil {
			return fmt.Errorf("tool %q schema is invalid: %w", spec.Name, err)
		}
		if err := validateValue(schema, schema, value, 0); err != nil {
			return fmt.Errorf("tool %q arguments do not match schema: %w", spec.Name, err)
		}
	}
	return nil
}

// resolveNativeSpec matches a terminal or stream call against the request
// declarations. Only an empty name is fatal; an undeclared, ambiguous, or
// type-mismatched call still returns a spec (zero when unresolved) plus a
// diagnostic note instead of aborting the turn.
func resolveNativeSpec(request Request, name, namespace, itemType string) (Spec, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Spec{}, "", fmt.Errorf("native tool call has no name")
	}
	if len(request.Specs) == 0 {
		return Spec{}, fmt.Sprintf("native response delivered tool call %q without a declared tool", name), nil
	}
	var candidates []Spec
	for _, spec := range request.Specs {
		if spec.Name != name {
			continue
		}
		if namespace != "" && spec.Namespace != namespace {
			continue
		}
		candidates = append(candidates, spec)
	}
	if len(candidates) == 0 && namespace != "" {
		for _, spec := range request.Specs {
			if spec.Namespace == namespace && (spec.OriginalName == name || spec.Name == name) {
				candidates = append(candidates, spec)
			}
		}
	}
	if len(candidates) == 0 && namespace == "" {
		for _, spec := range request.Specs {
			if spec.OriginalName == name {
				candidates = append(candidates, spec)
			}
		}
	}
	if len(candidates) == 0 {
		for _, spec := range request.Specs {
			if spec.Name == name && spec.Namespace != namespace {
				return Spec{}, fmt.Sprintf("native tool call %q namespace %q does not match declaration namespace %q", name, namespace, spec.Namespace), nil
			}
		}
		return Spec{}, fmt.Sprintf("native response delivered undeclared tool call %q", name), nil
	}
	if len(candidates) > 1 {
		return Spec{}, fmt.Sprintf("native tool name %q is ambiguous across declarations", name), nil
	}
	spec := candidates[0]
	custom := itemType == "custom_tool_call"
	if spec.Custom != custom {
		return spec, fmt.Sprintf("native tool call %q has the wrong tool type for its declaration", name), nil
	}
	return spec, "", nil
}

func firstNote(existing, next string) string {
	next = strings.TrimSpace(next)
	if existing != "" {
		return existing
	}
	return next
}

func validateStrictJSONObject(text string, maxDepth int) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("arguments are empty")
	}
	if _, err := parseStrictJSONObject(text, maxDepth); err != nil {
		return err
	}
	return nil
}

func parseStrictJSONObject(text string, maxDepth int) (map[string]any, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("arguments are empty")
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	value, err := decodeStrictJSONValue(decoder, 0, maxDepth)
	if err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("arguments contain a trailing JSON value")
		}
		return nil, fmt.Errorf("arguments contain trailing data: %w", err)
	}
	return object, nil
}

func decodeStrictJSONValue(decoder *json.Decoder, depth, maxDepth int) (any, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("arguments nesting exceeds %d levels", maxDepth)
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch value := token.(type) {
	case json.Delim:
		switch value {
		case '{':
			object := make(map[string]any)
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, fmt.Errorf("object key is not a string")
				}
				if _, exists := object[key]; exists {
					return nil, fmt.Errorf("arguments contain duplicate object key %q", key)
				}
				child, err := decodeStrictJSONValue(decoder, depth+1, maxDepth)
				if err != nil {
					return nil, err
				}
				object[key] = child
			}
			end, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			if end != json.Delim('}') {
				return nil, fmt.Errorf("object is not closed")
			}
			return object, nil
		case '[':
			var array []any
			for decoder.More() {
				child, err := decodeStrictJSONValue(decoder, depth+1, maxDepth)
				if err != nil {
					return nil, err
				}
				array = append(array, child)
			}
			end, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			if end != json.Delim(']') {
				return nil, fmt.Errorf("array is not closed")
			}
			return array, nil
		default:
			return nil, fmt.Errorf("unexpected JSON delimiter %q", value)
		}
	default:
		return value, nil
	}
}

func semanticJSONEqual(left, right string) bool {
	leftValue, err := parseStrictJSONValue(left)
	if err != nil {
		return false
	}
	rightValue, err := parseStrictJSONValue(right)
	if err != nil {
		return false
	}
	return reflect.DeepEqual(leftValue, rightValue)
}

func parseStrictJSONValue(text string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	value, err := decodeStrictJSONValue(decoder, 0, 64)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("trailing JSON value")
		}
		return nil, err
	}
	return value, nil
}

// Finish validates the terminal response once. After a successful Finish the
// turn accepts no more deltas and repeated calls return the same plan without
// producing a second delivery or settlement.
func (t *NativeTurn) Finish(responseRaw []byte, finish string) (*NativeDelivery, error) {
	if t.finished {
		return t.delivery, t.terminalErr
	}
	t.finished = true
	delivery, err := t.ValidateTerminal(responseRaw, finish)
	t.delivery, t.terminalErr = delivery, err
	return delivery, err
}

// ValidateTerminal reconciles every visible call and every completed snapshot
// with the terminal response object. A successful result is the only value
// from which the relay may construct its delivery.
func (t *NativeTurn) ValidateTerminal(responseRaw []byte, finish string) (*NativeDelivery, error) {
	if len(responseRaw) > t.limits.MaxBufferedBytes {
		return nil, fmt.Errorf("native terminal response exceeds the buffered byte limit")
	}
	var response nativeResponse
	if err := json.Unmarshal(responseRaw, &response); err != nil {
		return nil, fmt.Errorf("native terminal response is invalid: %w", err)
	}
	if response.ID != "" {
		if t.responseID != "" && t.responseID != response.ID {
			return nil, fmt.Errorf("native response id changed from %q to %q", t.responseID, response.ID)
		}
		t.responseID = response.ID
	}
	if strings.TrimSpace(finish) == "" {
		switch response.Status {
		case "incomplete":
			finish = "length"
		case "failed", "error":
			finish = "error"
		default:
			finish = "stop"
		}
	}
	// A terminal SSE event and the response object it carries must agree. An
	// event claiming completion cannot smuggle status:"incomplete" (which would
	// otherwise be treated as a usable turn), and an incomplete/errored event
	// cannot be reclassified by a forged status:"completed" body. Empty or
	// in_progress status is left to the existing finish/body checks below.
	if err := validateNativeTerminalAgreement(finish, response.Status); err != nil {
		return nil, err
	}
	terminal, err := t.parseTerminalCalls(response)
	if err != nil {
		return nil, err
	}
	if len(terminal) > t.limits.MaxCalls {
		return nil, fmt.Errorf("native tool call count exceeds %d", t.limits.MaxCalls)
	}
	if finish == "length" {
		if len(t.order) > 0 || len(terminal) > 0 {
			return nil, fmt.Errorf("incomplete native response cannot deliver a tool call")
		}
		return &NativeDelivery{}, nil
	}
	if finish == "error" || response.Status == "failed" || response.Status == "error" {
		return nil, fmt.Errorf("failed native response cannot deliver a tool call")
	}
	if len(t.order) == 0 {
		delivery := nativeDeliveryFromTerminal(terminal)
		delivery.Diagnostics = validateNativeRoundConstraints(t.request, terminal)
		return delivery, nil
	}
	if len(terminal) == 0 {
		return nil, fmt.Errorf("native terminal response omitted visible tool calls")
	}
	calls, err := t.reconcile(terminal)
	if err != nil {
		return nil, err
	}
	delivery := &NativeDelivery{Calls: make([]NativeCall, 0, len(calls))}
	for _, call := range calls {
		callCopy := NativeCall{
			ItemID: call.itemID, CallID: call.callID, Type: call.itemType,
			Name: call.name, Namespace: call.namespace, Arguments: call.arguments,
			Input: call.input, Custom: call.itemType == "custom_tool_call", Note: call.note,
		}
		if call.outputIndex >= 0 {
			index := call.outputIndex
			callCopy.OutputIndex = &index
		}
		delivery.Calls = append(delivery.Calls, callCopy)
	}
	delivery.Diagnostics = validateNativeRoundConstraints(t.request, calls)
	return delivery, nil
}

func (t *NativeTurn) parseTerminalCalls(response nativeResponse) ([]nativeTerminalCall, error) {
	var calls []nativeTerminalCall
	byItem := make(map[string]int)
	byCall := make(map[string]int)
	byIndex := make(map[int]int)
	for index := range response.Output {
		item := response.Output[index]
		if !nativeKnownItemType(item.Type) {
			return nil, fmt.Errorf("native response carries unsupported item type %q", item.Type)
		}
		if item.Type != "function_call" && item.Type != "custom_tool_call" {
			continue
		}
		if strings.TrimSpace(item.CallID) == "" {
			return nil, fmt.Errorf("native terminal tool call %q has no call id", item.Name)
		}
		if item.ID != "" {
			if previous, exists := byItem[item.ID]; exists {
				return nil, fmt.Errorf("native terminal output repeats item id %q (positions %d and %d)", item.ID, previous, index)
			}
			byItem[item.ID] = len(calls)
		}
		if item.CallID != "" {
			if previous, exists := byCall[item.CallID]; exists {
				return nil, fmt.Errorf("native terminal output repeats call id %q (positions %d and %d)", item.CallID, previous, index)
			}
			byCall[item.CallID] = len(calls)
		}
		if previous, exists := byIndex[index]; exists {
			return nil, fmt.Errorf("native terminal output reuses output position %d for calls %d and %d", index, previous, len(calls))
		}
		byIndex[index] = len(calls)
		spec, note, err := resolveNativeSpec(t.request, item.Name, item.Namespace, item.Type)
		if err != nil {
			return nil, err
		}
		arguments := ""
		input := ""
		hasInput := false
		if item.Type == "function_call" {
			arguments, _, err = nativeRawString(item.Arguments, true)
			if err != nil {
				return nil, fmt.Errorf("native tool call %q arguments are invalid: %w", item.Name, err)
			}
			if len([]byte(arguments)) > t.limits.MaxArgumentBytes {
				return nil, fmt.Errorf("native tool call %q arguments exceed the limit", item.Name)
			}
			value, err := parseStrictJSONObject(arguments, t.limits.MaxJSONDepth)
			if err != nil {
				return nil, fmt.Errorf("native tool call %q arguments are invalid: %w", item.Name, err)
			}
			if spec.Name != "" {
				if schemaErr := validateNativeSpecValue(spec, value); schemaErr != nil {
					note = firstNote(note, schemaErr.Error())
				}
			}
		} else {
			input, hasInput, err = nativeRawInput(item.Input)
			if err != nil {
				return nil, fmt.Errorf("native custom tool call %q input is invalid: %w", item.Name, err)
			}
			if !hasInput {
				return nil, fmt.Errorf("native custom tool call %q completed without input", item.Name)
			}
			if len([]byte(input)) > t.limits.MaxArgumentBytes {
				return nil, fmt.Errorf("native custom tool call %q input exceeds the limit", item.Name)
			}
		}
		calls = append(calls, nativeTerminalCall{
			itemID: item.ID, callID: item.CallID, outputIndex: index,
			itemType: item.Type, name: item.Name, namespace: item.Namespace,
			arguments: arguments, input: input, spec: spec, note: note,
		})
	}
	return calls, nil
}

func (t *NativeTurn) reconcile(terminal []nativeTerminalCall) ([]nativeTerminalCall, error) {
	byItem := make(map[string]int)
	byCall := make(map[string]int)
	byIndex := make(map[int]int)
	byName := make(map[string][]int)
	for index := range terminal {
		call := terminal[index]
		if call.itemID != "" {
			byItem[call.itemID] = index
		}
		if call.callID != "" {
			byCall[call.callID] = index
		}
		byIndex[call.outputIndex] = index
		byName[call.name] = appendUniqueIndex(byName[call.name], index)
		if call.spec.Name != "" && call.spec.Name != call.name {
			byName[call.spec.Name] = appendUniqueIndex(byName[call.spec.Name], index)
		}
		if call.spec.OriginalName != "" && call.spec.OriginalName != call.name {
			byName[call.spec.OriginalName] = appendUniqueIndex(byName[call.spec.OriginalName], index)
		}
	}
	matched := make(map[int]bool)
	for _, key := range t.order {
		call := t.calls[key]
		var candidates []int
		for _, alias := range nativeAliases(call.itemID, call.callID, call.outputIndex) {
			var index int
			var ok bool
			switch {
			case strings.HasPrefix(alias, "item:"):
				index, ok = byItem[strings.TrimPrefix(alias, "item:")]
			case strings.HasPrefix(alias, "call:"):
				index, ok = byCall[strings.TrimPrefix(alias, "call:")]
			case strings.HasPrefix(alias, "index:"):
				position, err := strconv.Atoi(strings.TrimPrefix(alias, "index:"))
				if err == nil {
					index, ok = byIndex[position]
				}
			}
			if ok && !containsInt(candidates, index) {
				candidates = append(candidates, index)
			}
		}
		if len(candidates) == 0 && call.name != "" {
			candidates = byName[call.name]
			if len(candidates) == 0 {
				if spec, _, err := resolveNativeSpec(t.request, call.name, call.namespace, call.itemType); err == nil && spec.Name != "" {
					candidates = byName[spec.Name]
				}
			}
		}
		if len(candidates) != 1 {
			return nil, fmt.Errorf("native visible tool call %q does not map to exactly one terminal call", call.name)
		}
		index := candidates[0]
		if matched[index] {
			return nil, fmt.Errorf("native terminal call at position %d matches more than one visible call", terminal[index].outputIndex)
		}
		matched[index] = true
		if err := t.reconcileNativeCall(call, terminal[index]); err != nil {
			return nil, err
		}
		terminal[index].note = firstNote(terminal[index].note, call.note)
		call.terminal = &terminal[index]
	}
	if len(matched) != len(terminal) {
		return nil, fmt.Errorf("native terminal response contains tool calls absent from the visible stream")
	}
	for _, snapshot := range t.snapshots {
		if snapshot.call.terminal == nil {
			return nil, fmt.Errorf("native completion snapshot has no terminal call")
		}
		terminalCall := *snapshot.call.terminal
		if strings.Contains(snapshot.kind, "custom") {
			if snapshot.input != terminalCall.input {
				return nil, fmt.Errorf("native custom tool call %q completed with different input", snapshot.call.name)
			}
			continue
		}
		if !semanticJSONEqual(snapshot.arguments, terminalCall.arguments) {
			return nil, fmt.Errorf("native tool call %q completed with arguments different from the terminal snapshot", snapshot.call.name)
		}
	}
	return terminal, nil
}

func (t *NativeTurn) reconcileNativeCall(call *nativeCall, terminal nativeTerminalCall) error {
	if call.itemID != "" && terminal.itemID != "" && call.itemID != terminal.itemID {
		return fmt.Errorf("native tool call item id changed from %q to %q", call.itemID, terminal.itemID)
	}
	if call.callID != "" && terminal.callID != "" && call.callID != terminal.callID {
		return fmt.Errorf("native tool call id changed from %q to %q", call.callID, terminal.callID)
	}
	if call.itemType != "" && call.itemType != terminal.itemType {
		return fmt.Errorf("native tool call %q changed type from %q to %q", call.name, call.itemType, terminal.itemType)
	}
	if call.name == "" {
		call.name = terminal.name
	}
	if terminal.name != "" && call.name != terminal.name {
		streamSpec, _, streamErr := resolveNativeSpec(t.request, call.name, call.namespace, call.itemType)
		terminalSpec, _, terminalErr := resolveNativeSpec(t.request, terminal.name, terminal.namespace, terminal.itemType)
		bothDeclared := streamErr == nil && terminalErr == nil && streamSpec.Name != "" && terminalSpec.Name != ""
		if bothDeclared && streamSpec.Name != terminalSpec.Name {
			return fmt.Errorf("native tool call name changed from %q to %q", call.name, terminal.name)
		}
		if streamSpec.Name != "" {
			call.name = streamSpec.Name
		} else {
			call.name = terminal.name
		}
	}
	if call.namespace != "" && terminal.namespace != "" && call.namespace != terminal.namespace {
		return fmt.Errorf("native tool call namespace changed from %q to %q", call.namespace, terminal.namespace)
	}
	if call.outputIndex != nil && *call.outputIndex != terminal.outputIndex {
		return fmt.Errorf("native tool call %q is at output index %d in the stream but %d in the terminal response", call.name, *call.outputIndex, terminal.outputIndex)
	}
	if call.itemID == "" {
		call.itemID = terminal.itemID
	}
	if call.callID == "" {
		call.callID = terminal.callID
	}
	if call.itemType == "" {
		call.itemType = terminal.itemType
	}
	if call.namespace == "" {
		call.namespace = terminal.namespace
	}
	if call.outputIndex == nil {
		index := terminal.outputIndex
		call.outputIndex = &index
	}
	if call.itemType == "custom_tool_call" {
		if call.completed {
			if call.input != terminal.input {
				return fmt.Errorf("native custom tool call %q completed with different input", call.name)
			}
		} else if !strings.HasPrefix(terminal.input, call.input) {
			return fmt.Errorf("native custom tool call %q visible input is not a prefix of the terminal input", call.name)
		}
		call.input = terminal.input
		return nil
	}
	if call.completed {
		if call.arguments != "" && !semanticJSONEqual(call.arguments, terminal.arguments) {
			return fmt.Errorf("native tool call %q completed with arguments different from the terminal snapshot", call.name)
		}
	} else if !strings.HasPrefix(terminal.arguments, call.arguments) {
		return fmt.Errorf("native tool call %q visible arguments are not a prefix of the terminal arguments", call.name)
	}
	call.arguments = terminal.arguments
	return nil
}

func containsInt(values []int, value int) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func appendUniqueIndex(values []int, value int) []int {
	if containsInt(values, value) {
		return values
	}
	return append(values, value)
}

// validateNativeTerminalAgreement rejects a mismatch between the SSE terminal
// event's finish and the status inside the response object. The event is the
// authority; a disagreeing body is a malformed or forged terminal.
func validateNativeTerminalAgreement(finish, status string) error {
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		return nil
	}
	switch finish {
	case "stop":
		if status == "incomplete" || status == "failed" || status == "error" || status == "in_progress" {
			return fmt.Errorf("native terminal event claims completion but response status is %q", status)
		}
	case "length":
		if status == "completed" || status == "failed" || status == "error" {
			return fmt.Errorf("native terminal event claims an incomplete turn but response status is %q", status)
		}
	case "error":
		if status == "completed" {
			return fmt.Errorf("native terminal event claims failure but response status is %q", status)
		}
	}
	return nil
}

// validateNativeRoundConstraints records choice, parallelism and call-limit
// contract observations as non-fatal diagnostics. The client executor owns
// recovering from a contract mismatch; the proxy forwards the turn rather than
// aborting it or cooling the account.
func validateNativeRoundConstraints(request Request, calls []nativeTerminalCall) []string {
	var notes []string
	if len(calls) == 0 {
		if request.Choice.Mode == ChoiceRequired || request.Choice.Mode == ChoiceNamed {
			notes = append(notes, "native response did not deliver the required tool call")
		}
		return notes
	}
	if !request.HasTools() {
		notes = append(notes, fmt.Sprintf("native response delivered %d tool call(s) without any declared tool", len(calls)))
	}
	switch request.Choice.Mode {
	case ChoiceNone:
		notes = append(notes, "native response delivered a tool call while tool_choice is none")
	case ChoiceNamed:
		if len(calls) != 1 {
			notes = append(notes, fmt.Sprintf("native named tool_choice requires exactly one call, got %d", len(calls)))
		}
		named := calls[0]
		if request.Choice.Name != named.name && request.Choice.Name != named.spec.Name && request.Choice.Name != named.spec.OriginalName {
			notes = append(notes, fmt.Sprintf("native response delivered %q while tool_choice names %q", named.name, request.Choice.Name))
		}
	}
	if request.Policy.Parallel != nil && !*request.Policy.Parallel && len(calls) > 1 {
		notes = append(notes, fmt.Sprintf("native response delivered %d calls while parallel_tool_calls is false", len(calls)))
	}
	if request.Policy.MaxCalls > 0 && len(calls) > request.Policy.MaxCalls {
		notes = append(notes, fmt.Sprintf("native response delivered %d calls, exceeding max_calls %d", len(calls), request.Policy.MaxCalls))
	}
	return notes
}

func nativeDeliveryFromTerminal(calls []nativeTerminalCall) *NativeDelivery {
	delivery := &NativeDelivery{Calls: make([]NativeCall, 0, len(calls))}
	for _, call := range calls {
		index := call.outputIndex
		delivery.Calls = append(delivery.Calls, NativeCall{
			OutputIndex: &index, ItemID: call.itemID, CallID: call.callID,
			Type: call.itemType, Name: call.name, Namespace: call.namespace,
			Arguments: call.arguments, Input: call.input,
			Custom: call.itemType == "custom_tool_call", Note: call.note,
		})
	}
	return delivery
}

// ValidateNativeResponsesOutput validates a terminal response body without a
// visible stream, inferring the finish reason from the response object. Prefer
// ValidateNativeResponsesTurn when the SSE terminal event is available: the
// event type is authoritative and cannot be spoofed by a disagreeing body.
func ValidateNativeResponsesOutput(raw json.RawMessage, request Request) error {
	return ValidateNativeResponsesTurn(raw, request, "")
}

// ValidateNativeResponsesTurn validates a terminal response body using the SSE
// terminal event's finish reason as the authoritative outcome. A response that
// claims status:"completed" while the event is response.incomplete (or vice
// versa) is rejected, so a non-stream collector cannot accept a truncated or
// forged turn that the streaming relay already refuses.
func ValidateNativeResponsesTurn(raw json.RawMessage, request Request, eventFinish string) error {
	turn := NewNativeTurn(request)
	finish := strings.TrimSpace(eventFinish)
	if finish == "" {
		var response nativeResponse
		if json.Unmarshal(raw, &response) == nil {
			switch response.Status {
			case "incomplete":
				finish = "length"
			case "failed", "error":
				finish = "error"
			}
		}
	}
	_, err := turn.Finish(raw, finish)
	return err
}
