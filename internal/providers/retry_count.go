package providers

import "errors"

// retryCountError carries the number of same-account wire retries that
// preceded a failure which is not itself a *Error (for example a body read
// failure after a successful token-refresh resend).
type retryCountError struct {
	err     error
	retries int
}

func (e *retryCountError) Error() string { return e.err.Error() }
func (e *retryCountError) Unwrap() error { return e.err }
func (e *retryCountError) RetryCount() int {
	if e == nil {
		return 0
	}
	return e.retries
}

// TagInternalRetries preserves the retry count on any error shape.
func TagInternalRetries(err error, retries int) error {
	if err == nil || retries <= 0 {
		return err
	}
	return &retryCountError{err: err, retries: retries}
}

// InternalRetriesOf extracts the retry count from a providers.Error or a
// TagInternalRetries wrapper.
func InternalRetriesOf(err error) int {
	if err == nil {
		return 0
	}
	var pe *Error
	if errors.As(err, &pe) && pe != nil {
		return pe.InternalRetries
	}
	type retryCounter interface{ RetryCount() int }
	var counted retryCounter
	if errors.As(err, &counted) && counted != nil {
		return counted.RetryCount()
	}
	return 0
}
