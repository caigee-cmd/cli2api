package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/core/admission"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

type admissionRequestState struct {
	lease      *admission.AdmissionLease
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

// beginRequestAdmission acquires the process-global and per-API-key admission
// layers after authentication and before the request body is read. The returned
// cleanup releases the admission lease and the progressive body-memory budget;
// callers must defer it for the whole request, including streaming responses.
//
// When Admission is nil (focused tests and embedders), this is a no-op and the
// legacy KeyInFlight path remains available.
func (h *Handler) beginRequestAdmission(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	if h == nil || h.Admission == nil {
		return r, func() {}, true
	}
	if r == nil {
		return r, func() {}, true
	}
	identity := h.requestIdentity(r)
	// The console identity is still business traffic when it reaches an
	// inference endpoint via /api/chat. It must take the global slot and the
	// ingress memory budget like any other request so a console-key caller
	// cannot bypass body parsing limits. It never consumes a named API-key
	// slot because the console key is operator traffic, not a client key.
	req := admission.AcquireRequest{}
	if identity.Kind == auth.KindKey && identity.KeyID != "" {
		req.APIKeyID = identity.KeyID
		// A positive per-key limit overrides the process default. Zero means
		// "use the configured default", preserving the single counter
		// authority while still letting an operator raise a specific key.
		if identity.MaxInFlight > 0 {
			req.APIKeyLimit = identity.MaxInFlight
			req.APIKeyLimitSet = true
		}
	}
	lease, err := h.Admission.TryAcquireLease(req)
	if err != nil {
		writeAdmissionHTTPError(w, r, err)
		return r, func() {}, false
	}
	state := &admissionRequestState{lease: lease}
	if budget := h.Admission.Memory(); budget != nil {
		bodyBudget, budgetErr := admission.NewBodyBudget(budget, h.maxInflatedBodyBytes())
		if budgetErr != nil {
			lease.Release()
			writeAdmissionHTTPError(w, r, budgetErr)
			return r, func() {}, false
		}
		state.bodyBudget = bodyBudget
	}
	cleanup := func() {
		if state.bodyBudget != nil {
			state.bodyBudget.Release()
		}
		state.lease.Release()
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
