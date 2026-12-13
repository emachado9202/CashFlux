// SPDX-License-Identifier: MIT

package plaid

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Plaid error codes the bank feed acts on.
const (
	// CodeItemLoginRequired means the bank login needs the person to sign in
	// again through Link's update mode.
	CodeItemLoginRequired = "ITEM_LOGIN_REQUIRED"
	// CodeMutationDuringPagination means the data changed while a
	// /transactions/sync loop was paging; the loop restarts from its first
	// cursor.
	CodeMutationDuringPagination = "TRANSACTIONS_SYNC_MUTATION_DURING_PAGINATION"
	// CodeRateLimitExceeded means Plaid asks the caller to slow down.
	CodeRateLimitExceeded = "RATE_LIMIT_EXCEEDED"
	// CodeItemNotFound means the access token no longer names an Item.
	CodeItemNotFound = "ITEM_NOT_FOUND"
)

// APIError is a non-success answer from Plaid. It never carries a token, and
// it leaves out Plaid's display_message, which is written for the person and
// could echo what they typed.
type APIError struct {
	// Status is the HTTP status code.
	Status int
	// Type and Code are Plaid's error_type and error_code, empty when the body
	// was not Plaid's JSON error shape.
	Type string
	Code string
	// RequestID is Plaid's request_id, for support.
	RequestID string
}

// Error describes the failure without any credential.
func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "plaid: HTTP %d", e.Status)
	if e.Type != "" {
		fmt.Fprintf(&b, " %s", e.Type)
	}
	if e.Code != "" {
		fmt.Fprintf(&b, " %s", e.Code)
	}
	if e.RequestID != "" {
		fmt.Fprintf(&b, " (request %s)", e.RequestID)
	}
	return b.String()
}

// Code returns err's Plaid error code, or "" when err is not a Plaid answer.
func Code(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

// IsLoginRequired reports whether err means the bank login needs the person
// to sign in again.
func IsLoginRequired(err error) bool { return Code(err) == CodeItemLoginRequired }

// IsRateLimited reports whether err is Plaid asking the caller to slow down.
func IsRateLimited(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.Status == http.StatusTooManyRequests || apiErr.Code == CodeRateLimitExceeded)
}

// errorBody is Plaid's JSON error envelope.
type errorBody struct {
	ErrorType string `json:"error_type"`
	ErrorCode string `json:"error_code"`
	RequestID string `json:"request_id"`
}

// newAPIError builds an APIError from a status and a (possibly non-JSON) body.
func newAPIError(status int, body []byte) *APIError {
	apiErr := &APIError{Status: status}
	var parsed errorBody
	if json.Unmarshal(body, &parsed) == nil {
		apiErr.Type, apiErr.Code, apiErr.RequestID = parsed.ErrorType, parsed.ErrorCode, parsed.RequestID
	}
	return apiErr
}
