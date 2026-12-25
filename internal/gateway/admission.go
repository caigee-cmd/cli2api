package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

type admissionRequestState struct {
	bodyBudget *admission.BodyBudget
}

type admissionStateContextKey struct{}

func withAdmissionState(ctx context.Context, state *admissionRequestState) context.Context {
	return context.WithValue(ctx, admissionStateContextKey{}, state)
}

func admissionStateFromContext(ctx context.Context) *admissionRequestState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(admissionStateContextKey{}).(*admissionRequestState)
	return state
}

// chargeRequestAnalysisBytes reserves the bytes of an already-read request
// body against the shared ingress memory budget. The JSON parser and decoded
// []byte stay owned by the request until cleanup, so this charge is released
// with the admission cleanup rather than when the raw body reader closes.
func chargeRequestAnalysisBytes(ctx context.Context, size int64) error {
	if size <= 0 {
		return nil
	}
	budget := bodyBudgetFromContext(ctx)
	if budget == nil {
		return nil
	}
	return budget.ReserveAnalysisBytes(ctx, size)
}
func bodyBudgetFromContext(ctx context.Context) *admission.BodyBudget {
	if state := admissionStateFromContext(ctx); state != nil {
		return state.bodyBudget
	}
	return nil
}

// beginRequestAdmission attaches the progressive ingress body-memory budget
// after authentication and before the request body is read. It does not enforce
// global, API-key or provider concurrency caps: account MaxInFlight is the sole
// request concurrency limit. The returned cleanup releases the body-memory
// budget; callers must defer it for the whole request, including streaming
// responses.
//
// When Admission is nil (focused tests and embedders), this is a no-op and the
// request runs without a process memory budget.
func (h *Handler) beginRequestAdmission(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	if h == nil || h.Admission == nil {
		return r, func() {}, true
	}
	if r == nil {
		return r, func() {}, true
	}
	state := &admissionRequestState{}
	if budget := h.Admission.Memory(); budget != nil {
		bodyBudget, budgetErr := admission.NewBodyBudget(budget, h.maxInflatedBodyBytes())
		if budgetErr != nil {
			writeAdmissionHTTPError(w, r, budgetErr)
			return r, func() {}, false
		}
		state.bodyBudget = bodyBudget
	}
	cleanup := func() {
		if state.bodyBudget != nil {
			state.bodyBudget.Release()
		}
	}
	return r.WithContext(withAdmissionState(r.Context(), state)), cleanup, true
}

func writeAdmissionHTTPError(w http.ResponseWriter, r *http.Request, err error) {
	var admissionErr *admission.Error
	if !errors.As(err, &admissionErr) {
		if errors.Is(err, context.Canceled) {
			return
		}
		writeErr(w, http.StatusServiceUnavailable, admission.CodeServiceUnavailable, err.Error())
		return
	}
	status := admissionErr.HTTPStatus()
	code := admissionErr.Code()
	message := admissionErr.Error()
	if retryAfter := admissionErr.RetryAfterHeader(); retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	path := ""
	if r != nil && r.URL != nil {
		path = r.URL.Path
	}
	switch {
	case strings.HasPrefix(path, "/v1beta/") || endpoint.IsGeminiPath(path):
		WriteGeminiHTTPError(w, &chatHTTPError{Status: status, Code: code, Message: message})
	case path == endpoint.MessagesPath:
		errType := "api_error"
		if status == http.StatusTooManyRequests {
			errType = "rate_limit_error"
		}
		writeAnthropicError(w, status, errType, message)
	case path == endpoint.EmbeddingsPath:
		WriteEmbeddingsHTTPError(w, &chatHTTPError{Status: status, Code: code, Message: message})
	default:
		writeErr(w, status, code, message)
	}
}
