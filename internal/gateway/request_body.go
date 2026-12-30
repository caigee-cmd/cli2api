package gateway

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

// Compressed request bodies.
//
// A long chat request is mostly redundant: the same system prompt, the same tool
// schemas, and the same indentation repeated across every message. A real 60-turn
// history compresses roughly 100-300x with plain gzip, which matters when the
// caller reaches the gateway through a proxy with a fixed response budget
// (Cloudflare's 120s Proxy Read Timeout is not configurable below Enterprise):
// uploading a multi-megabyte body can consume that budget before the origin even
// starts working, and no amount of upstream-side streaming can recover a request
// whose body never arrived.
//
// Decoding is strictly opt-in on the caller: without a Content-Encoding header
// the body is read exactly as before, so clients that never compress see no
// behaviour change at all.
//
// Two limits are enforced independently:
//   - the wire limit counts compressed bytes, bounding how much we read off the
//     socket before deciding the request is too large;
//   - the inflated limit counts decompressed bytes, which is the actual memory
//     the JSON decoder will touch. Without it a small gzip body could expand to
//     gigabytes (a "zip bomb") and pin the process.
//
// An unknown encoding is rejected rather than ignored: silently treating a zstd
// body as JSON would produce a confusing syntax error instead of naming the
// unsupported encoding.

// ErrUnsupportedContentEncoding reports a Content-Encoding the gateway cannot
// decode. Callers turn it into a 415.
var ErrUnsupportedContentEncoding = errors.New("unsupported content encoding")

// ErrInflatedBodyTooLarge is returned when a decompressed body exceeds the
// inflated limit. Unlike io.LimitReader, this is a hard reject: the caller
// must not continue with a truncated body.
var ErrInflatedBodyTooLarge = errors.New("decompressed request body too large")

// decodeRequestBody returns a reader for the request body with any supported
// Content-Encoding removed.
//
// The returned reader must be closed by the caller only when it is not the raw
// body; requestBodyReader handles that.
func decodeRequestBody(w http.ResponseWriter, r *http.Request, wireLimit, inflatedLimit int64) requestBodyReader {
	var budget *admission.BodyBudget
	if r != nil {
		budget = bodyBudgetFromContext(r.Context())
	}
	body := http.MaxBytesReader(w, r.Body, wireLimit)
	encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	// A client may send a preference list; only a single applied encoding is
	// meaningful on a request, so anything else is rejected below.
	switch encoding {
	case "", "identity":
		var reader io.Reader = body
		if budget != nil {
			reader = budget.Wrap(r.Context(), reader)
		}
		return requestBodyReader{Reader: reader, raw: body, budget: budget}
	case "gzip", "x-gzip":
		// The gzip header itself is tiny, but read it through the same wire
		// limiter so a hostile client cannot stream megabytes of compressed
		// garbage into the decompressor's input buffer.
		gz, err := gzip.NewReader(body)
		if err != nil {
			return requestBodyReader{err: fmt.Errorf("invalid gzip body: %w", err), raw: body, budget: budget}
		}
		var reader io.Reader = &inflatedLimitReader{r: gz, n: inflatedLimit}
		if budget != nil {
			reader = budget.Wrap(r.Context(), reader)
		}
		return requestBodyReader{
			Reader: reader,
			gz:     gz,
			raw:    body,
			budget: budget,
		}
	default:
		return requestBodyReader{err: fmt.Errorf("%w: %s", ErrUnsupportedContentEncoding, encoding), raw: body, budget: budget}
	}
}

// inflatedLimitReader bounds decompressed reads the way http.MaxBytesReader
// bounds the wire: reading past the limit returns a distinct error instead of
// a silent EOF, so the JSON decoder cannot treat a truncated object as a
// syntax typo or, worse, succeed on a prefix that happens to be valid JSON.
type inflatedLimitReader struct {
	r io.Reader
	n int64
}

func (r *inflatedLimitReader) Read(p []byte) (int, error) {
	if r.n < 0 {
		return 0, ErrInflatedBodyTooLarge
	}
	if r.n == 0 {
		return r.rejectIfMore()
	}
	if int64(len(p)) > r.n {
		p = p[:r.n]
	}
	n, err := r.r.Read(p)
	r.n -= int64(n)
	if r.n == 0 && err == nil {
		if _, peekErr := r.rejectIfMore(); peekErr != nil {
			return n, peekErr
		}
	}
	return n, err
}

func (r *inflatedLimitReader) rejectIfMore() (int, error) {
	var buf [1]byte
	n, err := r.r.Read(buf[:])
	if n > 0 {
		r.n = -1
		return 0, ErrInflatedBodyTooLarge
	}
	if err == nil {
		return 0, nil
	}
	return 0, err
}

// requestBodyReader is the decoded body plus the handles needed to release it
// without leaking the gzip reader.
type requestBodyReader struct {
	io.Reader
	gz     *gzip.Reader
	raw    io.Closer
	budget *admission.BodyBudget
	err    error
}

func (b requestBodyReader) readForParsing(ctx context.Context, limit int64) ([]byte, error) {
	if b.err != nil {
		return nil, b.err
	}
	data, err := readConversationBody(b, limit)
	if err != nil {
		return nil, err
	}
	if err := chargeRequestAnalysisBytes(ctx, int64(len(data))); err != nil {
		return nil, err
	}
	return data, nil
}

// Close releases the gzip reader and the underlying body.
func (b requestBodyReader) Close() error {
	var firstErr error
	if b.gz != nil {
		// Close on the gzip reader does not close the underlying reader, so
		// both are closed. A decode error in the trailer is not worth reporting
		// here: the body was already consumed by the caller.
		if err := b.gz.Close(); err != nil && !errors.Is(err, gzip.ErrChecksum) {
			firstErr = err
		}
	}
	if b.raw != nil {
		if err := b.raw.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if b.budget != nil {
		b.budget.Release()
	}
	return firstErr
}

func isRequestBodyTooLarge(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrInflatedBodyTooLarge) || errors.Is(err, admission.ErrBodyBudgetExhausted) {
		return true
	}
	var maxBytes *http.MaxBytesError
	return errors.As(err, &maxBytes)
}

// writeRequestBodyError reports ingress failures in the OpenAI error envelope.
func writeRequestBodyError(w http.ResponseWriter, err error) {
	status, code, msg := classifyRequestBodyError(err)
	writeErr(w, status, code, msg)
}

// writeAnthropicRequestBodyError is the /v1/messages counterpart: same status
// and message, but the Anthropic error envelope this endpoint already uses.
func writeAnthropicRequestBodyError(w http.ResponseWriter, err error) {
	status, _, msg := classifyRequestBodyError(err)
	kind := "invalid_request_error"
	if status == http.StatusRequestTimeout {
		kind = "api_error"
	}
	writeAnthropicError(w, status, kind, msg)
}

func classifyRequestBodyError(err error) (status int, code, msg string) {
	var admissionErr *admission.Error
	if errors.As(err, &admissionErr) {
		return admissionErr.HTTPStatus(), admissionErr.Code(), admissionErr.Error()
	}
	if errors.Is(err, ErrUnsupportedContentEncoding) {
		return http.StatusUnsupportedMediaType, "unsupported_content_encoding", err.Error()
	}
	if isRequestBodyTooLarge(err) {
		return http.StatusRequestEntityTooLarge, "invalid_request", "request body too large"
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return http.StatusRequestTimeout, "request_timeout", "timed out reading request body"
	}
	return http.StatusBadRequest, "invalid_request", err.Error()
}
