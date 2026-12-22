// SPDX-License-Identifier: MIT

package backendrpc

import "time"

// Bank-feed method names (docs/BANK_FEED_PLAID.md). Every method requires an
// authenticated caller with access to the addressed workspace; the ones that
// change a connection need write access.
//
// Field names stay generic on purpose: an "enrollment" is a bank login, which
// Plaid calls an Item, and every EnrollmentID holds Plaid's item_id.
const (
	MethodBankFeedStatus       = "/cashflux.v2.BankFeed/Status"
	MethodBankFeedSetInboxKey  = "/cashflux.v2.BankFeed/SetInboxKey"
	MethodBankFeedStartLink    = "/cashflux.v2.BankFeed/StartLink"
	MethodBankFeedCompleteLink = "/cashflux.v2.BankFeed/CompleteLink"
	MethodBankFeedPullInbox    = "/cashflux.v2.BankFeed/PullInbox"
	MethodBankFeedAckInbox     = "/cashflux.v2.BankFeed/AckInbox"
	MethodBankFeedRefreshNow   = "/cashflux.v2.BankFeed/RefreshNow"
	MethodBankFeedDisconnect   = "/cashflux.v2.BankFeed/Disconnect"
)

// Bank connection states.
const (
	BankConnectionActive      = "active"
	BankConnectionNeedsSignin = "needs_signin"
)

// Structured reasons (rpcprotocol.HasReason) of a refused bank key or link.
const (
	// BankErrKeyMismatch: the inbox key the device holds is not the one the
	// workspace registered, or the registered one cannot be replaced because a
	// bank is connected.
	BankErrKeyMismatch = "BANK_KEY_MISMATCH"
	// BankErrClientOutdated: the request came from an older app that does not
	// say which inbox key it holds; reloading the app fixes it.
	BankErrClientOutdated = "BANK_CLIENT_OUTDATED"
)

// BankWorkspace addresses the shared workspace a bank connection belongs to.
// Owner is empty for the caller's own workspace.
type BankWorkspace struct {
	Owner     string `json:"owner,omitempty"`
	Workspace string `json:"workspace"`
}

// WorkspaceOwner is the account the request addresses, for the server's
// entitlement check: a shared workspace is paid for by its owner.
func (w BankWorkspace) WorkspaceOwner() string { return w.Owner }

// BankAccount is one account of a bank connection, as the bank names it.
type BankAccount struct {
	// AccountID is Plaid's account_id.
	AccountID string `json:"accountId"`
	Name      string `json:"name"`
	// Type and Subtype are Plaid's ("depository" / "checking", "credit" /
	// "credit card", …).
	Type     string `json:"type"`
	Subtype  string `json:"subtype,omitempty"`
	Currency string `json:"currency"`
	// LastFour is Plaid's mask: the account number's last digits.
	LastFour string `json:"lastFour,omitempty"`
}

// Bank connection status reasons.
const (
	// BankReasonLoginRequired: the bank needs the person to sign in again
	// (Plaid's ITEM_LOGIN_REQUIRED), with Status BankConnectionNeedsSignin.
	BankReasonLoginRequired = "ITEM_LOGIN_REQUIRED"
	// BankReasonPendingDisconnect: the login still works but will soon need
	// the person (Plaid's PENDING_DISCONNECT), with Status BankConnectionActive.
	BankReasonPendingDisconnect = "pending_disconnect"
)

// Plaid's transaction update states, reported in BankConnection.UpdateStatus.
const (
	// BankUpdateNotReady: Plaid is still getting the first transactions.
	BankUpdateNotReady = "NOT_READY"
	// BankUpdateInitialComplete: the last 30 days are in; older history is
	// still coming.
	BankUpdateInitialComplete = "INITIAL_UPDATE_COMPLETE"
	// BankUpdateHistoricalComplete: the whole history asked for is in.
	BankUpdateHistoricalComplete = "HISTORICAL_UPDATE_COMPLETE"
)

// BankConnection is one bank login linked to a workspace.
type BankConnection struct {
	// EnrollmentID is the bank login's id (Plaid's item_id).
	EnrollmentID string `json:"enrollmentId"`
	Institution  string `json:"institution"`
	// Status is BankConnectionActive or BankConnectionNeedsSignin.
	Status string `json:"status"`
	// StatusReason says why, when the bank needs the person now
	// (BankReasonLoginRequired, or another Plaid error code) or soon
	// (BankReasonPendingDisconnect).
	StatusReason string `json:"statusReason,omitempty"`
	// UpdateStatus is how far Plaid has got preparing the login's
	// transactions (BankUpdateNotReady, …); empty before the first check.
	UpdateStatus  string        `json:"updateStatus,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	LastSuccessAt time.Time     `json:"lastSuccessAt,omitempty"`
	Accounts      []BankAccount `json:"accounts,omitempty"`
}

// BankFeedStatusRequest asks for a workspace's bank connections.
type BankFeedStatusRequest struct {
	BankWorkspace
}

// BankFeedStatusResponse lists a workspace's bank connections.
type BankFeedStatusResponse struct {
	// Enabled is false when the server has no Plaid configuration.
	Enabled bool `json:"enabled"`
	// HasInboxKey reports whether the workspace registered its inbox key, and
	// InboxPublicKey is that key, so a device can tell whether the key it holds
	// is the one the server seals to.
	HasInboxKey    bool             `json:"hasInboxKey"`
	InboxPublicKey []byte           `json:"inboxPublicKey,omitempty"`
	Connections    []BankConnection `json:"connections,omitempty"`
	// EnrollmentsUsed and EnrollmentsLimit are the server's count of bank logins
	// ever created, removed ones included, and the plan's limit on them (0
	// means no limit). Plaid's Trial plan allows 10 and never gives one back.
	EnrollmentsUsed  int `json:"enrollmentsUsed"`
	EnrollmentsLimit int `json:"enrollmentsLimit"`
}

// SetBankInboxKeyRequest registers the public key the workspace's devices
// open inbox items with. While the workspace has a bank connected, a different
// key than the registered one is refused with BankErrKeyMismatch: only the
// server's operator can replace it then.
type SetBankInboxKeyRequest struct {
	BankWorkspace
	PublicKey []byte `json:"publicKey"`
}

// SetBankInboxKeyResponse acknowledges SetBankInboxKeyRequest.
type SetBankInboxKeyResponse struct{}

// StartBankLinkRequest begins a Plaid Link session.
type StartBankLinkRequest struct {
	BankWorkspace
	// UseLastConnections confirms linking a new bank when only a few of the
	// plan's bank logins are left. Repairing an existing login never needs it.
	UseLastConnections bool `json:"useLastConnections,omitempty"`
	// RepairEnrollmentID names the login to repair: Link opens in update mode
	// for it, and no new login is used.
	RepairEnrollmentID string `json:"repairEnrollmentId,omitempty"`
	// PublicKey is the inbox public key the device holds the private half of.
	// The server links a bank only when it is the registered one, so history is
	// never sealed to a key somebody else registered. An older app omits it and
	// is refused with BankErrClientOutdated.
	PublicKey []byte `json:"publicKey,omitempty"`
}

// StartBankLinkResponse carries what Plaid Link needs.
type StartBankLinkResponse struct {
	// LinkToken opens Plaid Link (its "token" option).
	LinkToken string `json:"linkToken"`
	// Expiration is when LinkToken stops working.
	Expiration time.Time `json:"expiration,omitempty"`
	// Environment is "sandbox" or "production".
	Environment string `json:"environment"`
	// SessionID is single-use, bound to this person and workspace, and
	// expires; CompleteLink names it.
	SessionID string `json:"sessionId"`
}

// CompleteBankLinkRequest hands the server what Plaid Link returned.
// Completing the same session again, after a lost reply, answers with the
// connection it already made.
type CompleteBankLinkRequest struct {
	BankWorkspace
	SessionID string `json:"sessionId"`
	// PublicToken is Link's onSuccess public_token. A repair session needs
	// none: update mode keeps the login's access token.
	PublicToken string `json:"publicToken,omitempty"`
	// Institution and InstitutionID are Link's metadata.institution name and
	// institution_id.
	Institution   string `json:"institution,omitempty"`
	InstitutionID string `json:"institutionId,omitempty"`
	// PublicKey is the device's inbox public key, checked again as in
	// StartBankLinkRequest.
	PublicKey []byte `json:"publicKey,omitempty"`
}

// CompleteBankLinkResponse describes the linked connection.
type CompleteBankLinkResponse struct {
	Connection BankConnection `json:"connection"`
}

// BankInboxItem is one sealed item of a bank login's change stream waiting
// for the workspace's devices.
type BankInboxItem struct {
	ID           int64  `json:"id"`
	EnrollmentID string `json:"enrollmentId"`
	// Seq orders a login's items; apply them in this order.
	Seq int64 `json:"seq"`
	// Full marks an item holding the login's whole current history; it
	// replaced every earlier item of the login.
	Full         bool      `json:"full,omitempty"`
	Encapsulated []byte    `json:"encapsulated"`
	Ciphertext   []byte    `json:"ciphertext"`
	CreatedAt    time.Time `json:"createdAt"`
}

// PullBankInboxRequest asks for a workspace's waiting items.
type PullBankInboxRequest struct {
	BankWorkspace
}

// PullBankInboxResponse lists a workspace's waiting items, by login then Seq.
type PullBankInboxResponse struct {
	Items []BankInboxItem `json:"items,omitempty"`
}

// AckBankInboxRequest reports items a device has imported; the server
// deletes them.
type AckBankInboxRequest struct {
	BankWorkspace
	IDs []int64 `json:"ids"`
}

// AckBankInboxResponse counts the items acknowledged.
type AckBankInboxResponse struct {
	Acked int `json:"acked"`
}

// RefreshBankNowRequest asks the server to fetch now. An empty EnrollmentID
// fetches every connection of the workspace.
type RefreshBankNowRequest struct {
	BankWorkspace
	EnrollmentID string `json:"enrollmentId,omitempty"`
	// FullHistory fetches the bank's whole history again instead of only what
	// changed, as one Full item, for an account linked after its bank was
	// connected. Importing it again changes nothing that is already there.
	FullHistory bool `json:"fullHistory,omitempty"`
}

// RefreshBankNowResponse reports how many connections were fetched.
type RefreshBankNowResponse struct {
	Fetched int `json:"fetched"`
}

// DisconnectBankRequest removes a bank connection.
type DisconnectBankRequest struct {
	BankWorkspace
	EnrollmentID string `json:"enrollmentId"`
}

// DisconnectBankResponse acknowledges DisconnectBankRequest.
type DisconnectBankResponse struct{}
