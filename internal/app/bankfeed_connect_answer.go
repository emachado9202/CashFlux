// SPDX-License-Identifier: MIT

package app

import (
	"errors"
	"strings"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// bankConnectReply is what the bank connection page (web/bank-connect.js)
// answered for one attempt.
type bankConnectReply struct {
	// Kind is "success", "cancel" or "failure".
	Kind string
	// PublicToken, Institution and InstitutionID are Plaid Link's onSuccess
	// public_token and metadata.institution, for a success.
	PublicToken   string
	Institution   string
	InstitutionID string
	// ErrorCode is Plaid's error_code for a failure, when it gave one.
	ErrorCode string
}

// errBankConnectNoToken means Plaid Link reported success for a new
// connection without the public token the server must exchange.
var errBankConnectNoToken = errors.New("the bank sign-in returned no token")

// errBankConnectFailed means Plaid Link or the page reported a failure.
var errBankConnectFailed = errors.New("the bank sign-in did not finish")

// bankConnectAnswerFor turns the page's reply into the answer to complete on
// the server, for the session start opened. A repair (Plaid's update mode)
// keeps the login's access token, so no public token is sent even when Link
// returns one: the server only marks the login active again. A new connection
// needs the public token.
func bankConnectAnswerFor(start backendrpc.StartBankLinkResponse, reply bankConnectReply, repair bool) (bankConnectAnswer, error) {
	switch reply.Kind {
	case "cancel":
		return bankConnectAnswer{Cancelled: true}, nil
	case "success":
	default:
		return bankConnectAnswer{}, errBankConnectFailed
	}
	link := backendrpc.CompleteBankLinkRequest{SessionID: start.SessionID,
		Institution: strings.TrimSpace(reply.Institution), InstitutionID: strings.TrimSpace(reply.InstitutionID)}
	if !repair {
		link.PublicToken = strings.TrimSpace(reply.PublicToken)
		if link.PublicToken == "" {
			return bankConnectAnswer{}, errBankConnectNoToken
		}
	}
	return bankConnectAnswer{Link: link}, nil
}

// bankConnectAnswer is what the bank sign-in returned: the link to complete on
// the server, or that the person cancelled.
type bankConnectAnswer struct {
	Cancelled bool
	Link      backendrpc.CompleteBankLinkRequest
}
