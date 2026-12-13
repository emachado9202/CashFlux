// SPDX-License-Identifier: MIT

package teller

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Error codes and code prefixes Teller documents that callers act on.
const (
	// CodeDisconnectedPrefix starts every code that means the bank login needs
	// repair through Teller Connect, such as
	// "enrollment.disconnected.user_action.mfa_required".
	CodeDisconnectedPrefix = "enrollment.disconnected"
	// CodeAccountClosed means the bank account no longer exists.
	CodeAccountClosed = "account.closed"
)

// APIError is a non-success answer from the Teller API. It never carries the
// access token.
type APIError struct {
	// Status is the HTTP status code.
	Status int
	// Code is Teller's machine-readable error code, empty when the body was
	// not Teller's JSON error shape (a proxy's HTML page, for example).
	Code string
	// Message is Teller's human-readable explanation, when present.
	Message string
}

// Error describes the failure without any credential.
func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "teller: HTTP %d", e.Status)
	if e.Code != "" {
		fmt.Fprintf(&b, " %s", e.Code)
	}
	if e.Message != "" {
		fmt.Fprintf(&b, ": %s", e.Message)
	}
	return b.String()
}

// IsDisconnected reports whether err means the enrollment's bank login needs
// repair: Teller answered 404 with an "enrollment.disconnected…" code.
func IsDisconnected(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) &&
		apiErr.Status == http.StatusNotFound &&
		strings.HasPrefix(apiErr.Code, CodeDisconnectedPrefix)
}

// IsAccountClosed reports whether err means the bank account was closed
// (HTTP 410, code "account.closed").
func IsAccountClosed(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) &&
		apiErr.Status == http.StatusGone &&
		apiErr.Code == CodeAccountClosed
}

// IsRateLimited reports whether err is Teller asking the caller to slow down
// (HTTP 429).
func IsRateLimited(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests
}

// errorBody is Teller's JSON error envelope.
type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// newAPIError builds an APIError from a status and a (possibly non-JSON) body.
func newAPIError(status int, body []byte) *APIError {
	apiErr := &APIError{Status: status}
	var parsed errorBody
	if json.Unmarshal(body, &parsed) == nil {
		apiErr.Code = parsed.Error.Code
		apiErr.Message = parsed.Error.Message
	}
	return apiErr
}
