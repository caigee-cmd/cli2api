package gateway

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

// recordEntryRejection writes one terminal log row for a request rejected
// before Prepare could start it: malformed body, key concurrency, or a route
// resolution error. The entry request id is allocated before auth, so a client
// holding it can always find the reason for the rejection.
func (h *Handler) recordEntryRejection(r *http.Request, model string, kind, code, message string) {
	if h == nil || h.Recorder == nil || r == nil {
		return
	}
	id := executor.EntryRequestIDFromContext(r.Context())
	if id == "" {
		return
	}
	if h.Recorder.WasDeclared(id) {
		return
	}
	now := time.Now().UTC()
	entry := accounts.RequestLog{
		ID:             id,
		CreatedAt:      now,
		FinishedAt:     &now,
		Status:         accounts.RequestStatusError,
		RequestedModel: strings.TrimSpace(model),
		ErrorKind:      kind,
		ErrorCode:      code,
		ErrorMessage:   message,
		RequestState:   executor.RequestStateNotSent,
	}
	h.Recorder.Start(entry)
	h.Recorder.Finish(entry)
	h.Recorder.Finalize(id)
}

// recordPrepareRejection classifies a pre-execution Prepare failure and writes
// the same terminal row as an entry rejection. Prepare failures that already
// started a log are skipped via WasDeclared.
func (h *Handler) recordPrepareRejection(r *http.Request, model string, err error) {
	if err == nil {
		return
	}
	if errors.Is(err, errKeyConcurrencyLimited) {
		h.recordEntryRejection(r, model, accounts.KindRateLimit, "rate_limit", err.Error())
		return
	}
	var prepareErr *chatHTTPError
	if errors.As(err, &prepareErr) && prepareErr != nil {
		kind := accounts.KindInvalidRequest
		if prepareErr.Status == http.StatusTooManyRequests {
			kind = accounts.KindRateLimit
		} else if prepareErr.Status >= 500 {
			kind = accounts.KindUnavailable
		}
		h.recordEntryRejection(r, model, kind, prepareErr.Code, prepareErr.Message)
		return
	}
	classified := ClassifyAPIError(err)
	h.recordEntryRejection(r, model, classified.Kind, classified.Code, classified.Message)
}
