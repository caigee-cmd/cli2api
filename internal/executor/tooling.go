package executor

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func canonicalTooling(req translate.ChatRequest, native *translate.NativeResponsesRequest) (toolcall.Request, error) {
	tools, choice, parallel := req.Tools, req.ToolChoice, req.ParallelToolCalls
	protocol := toolcall.NormalizeProtocol(req.Protocol)
	if native != nil {
		protocol = toolcall.ProtocolResponses
		var nativeParallel json.RawMessage
		tools, choice, nativeParallel = native.ToolingFields()
		parsedParallel, parseErr := parseParallelFlag(nativeParallel)
		if parseErr != nil {
			return toolcall.Request{}, &PrepareError{Status: http.StatusBadRequest, Code: "invalid_tool_request", Message: parseErr.Error()}
		}
		parallel = parsedParallel
	}
	request, err := toolcall.ParseRequest(protocol, tools, choice, parallel, toolcall.RepairSafe)
	if err != nil {
		return toolcall.Request{}, &PrepareError{Status: http.StatusBadRequest, Code: "invalid_tool_request", Message: err.Error()}
	}
	if request.HasTools() {
		request.Policy.NativeStrict = request.Policy.Schema == toolcall.SchemaStrict
	}
	return request, nil
}

func parseParallelFlag(raw json.RawMessage) (*bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("parallel_tool_calls must be a boolean")
	}
	return &value, nil
}

func toolingFromRequest(req translate.ChatRequest) toolcall.Request {
	request, err := canonicalTooling(req, nil)
	if err != nil {
		return toolcall.Request{}
	}
	return request
}

// validateChatToolResult validates a buffered Chat result before dispatch
// accounting is allowed to mark the account and attempt successful.
func validateChatToolResult(request toolcall.Request, result ChatResult) error {
	turn, err := toolcall.ReduceChatCompletion(request, result.Content, result.Reasoning, result.FinishReason, result.ToolCalls)
	if err != nil {
		return err
	}
	return turn.Validate()
}

func validateNativeToolResult(request toolcall.Request, result NativeResponseResult) error {
	if len(result.Response) == 0 {
		return nil
	}
	// The SSE terminal event's finish reason is authoritative: a body that
	// claims status:"completed" inside response.incomplete (or vice versa) must
	// not be accepted by the non-stream path just because it has no visible
	// stream to reconcile against.
	return toolcall.ValidateNativeResponsesTurn(result.Response, request, result.FinishReason)
}

func upstreamToolValidationError(err error) (Classified, error) {
	classified := Classified{
		Kind:    accounts.KindInvalidRequest,
		Status:  http.StatusBadGateway,
		Code:    "invalid_upstream_tool_call",
		Type:    "api_error",
		Message: err.Error(),
	}
	return classified, NewExecutionError(classified, err)
}

func (e ChatExecutor) itemSupportsTooling(item Item, model string, request toolcall.Request) bool {
	if !request.HasTools() {
		return true
	}
	accountModel := AccountModelID(item, model)
	nativeModel := NativeModelID(item, accountModel)
	if itemDeclaresNoTools(item, accountModel, nativeModel) {
		return false
	}
	profile := providers.ToolProfileFor(itemProvider(item), nativeModel)
	if !profile.SupportsTools() {
		return false
	}
	if !profile.SupportsChoice(request.Choice.Mode) {
		return false
	}
	if request.Policy.Parallel != nil && !*request.Policy.Parallel && !profile.ParallelOff {
		return false
	}
	if request.Policy.Schema == toolcall.SchemaStrict && !profile.StrictSchema {
		return false
	}
	return true
}

func itemDeclaresNoTools(item Item, models ...string) bool {
	for _, listed := range item.NoToolsModels {
		listedID := CanonicalModelID(listed)
		if listedID == "" {
			continue
		}
		for _, candidate := range models {
			if CanonicalModelID(candidate) == listedID {
				return true
			}
		}
	}
	return false
}

func toolCapabilityError(provider, model string, request toolcall.Request) error {
	reason := "tools"
	if request.Choice.Mode != "" && request.Choice.Mode != toolcall.ChoiceUnspecified {
		reason = "tool_choice " + string(request.Choice.Mode)
	}
	if request.Policy.Parallel != nil && !*request.Policy.Parallel {
		reason = "parallel_tool_calls=false"
	}
	if request.Policy.Schema == toolcall.SchemaStrict {
		reason = "strict tool schema"
	}
	provider = firstNonEmpty(provider, "the selected provider")
	return NewExecutionError(Classified{
		Kind:    accounts.KindInvalidRequest,
		Status:  http.StatusBadRequest,
		Code:    "tool_capability_unavailable",
		Type:    "invalid_request_error",
		Message: fmt.Sprintf("%s cannot enforce %s for model %s", provider, reason, model),
	}, nil)
}
