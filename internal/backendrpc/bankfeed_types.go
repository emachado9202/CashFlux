// SPDX-License-Identifier: MIT

package backendrpc

import "time"

// Bank-feed method names (docs/TELLER_BANK_FEED.md). Every method requires an
// authenticated caller with access to the addressed workspace; the ones that
// change a connection need write access.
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
	AccountID string `json:"accountId"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Subtype   string `json:"subtype,omitempty"`
	Currency  string `json:"currency"`
	LastFour  string `json:"lastFour,omitempty"`
	Status    string `json:"status,omitempty"`
}

// BankConnection is one bank login linked to a workspace.
type BankConnection struct {
	EnrollmentID string `json:"enrollmentId"`
	Institution  string `json:"institution"`
	// Status is BankConnectionActive or BankConnectionNeedsSignin.
	Status string `json:"status"`
	// StatusReason is the bank's reason when it needs the person, such as
	// "disconnected.user_action.mfa_required".
	StatusReason  string        `json:"statusReason,omitempty"`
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
	// Enabled is false when the server has no Teller configuration.
	Enabled bool `json:"enabled"`
	// HasInboxKey reports whether the workspace registered its inbox key, and
	// InboxPublicKey is that key, so a device can tell whether the key it holds
	// is the one the server seals to.
	HasInboxKey    bool             `json:"hasInboxKey"`
	InboxPublicKey []byte           `json:"inboxPublicKey,omitempty"`
	Connections    []BankConnection `json:"connections,omitempty"`
	// EnrollmentsUsed and EnrollmentsLimit are the server's count of bank logins
	// ever created and Teller's limit for its environment (0 means no limit).
	EnrollmentsUsed  int `json:"enrollmentsUsed"`
	EnrollmentsLimit int `json:"enrollmentsLimit"`
}

// SetBankInboxKeyRequest registers the public key the workspace's devices
// open inbox items with.
type SetBankInboxKeyRequest struct {
	BankWorkspace
	PublicKey []byte `json:"publicKey"`
}

// SetBankInboxKeyResponse acknowledges SetBankInboxKeyRequest.
type SetBankInboxKeyResponse struct{}

// StartBankLinkRequest begins a Teller Connect session.
type StartBankLinkRequest struct {
	BankWorkspace
	// UseLastConnections confirms linking a new bank when only a few of
	// Teller's enrollments are left. Repairing an existing login never needs it.
	UseLastConnections bool `json:"useLastConnections,omitempty"`
	// RepairEnrollmentID names the login Teller Connect will repair; repairing
	// reuses the enrollment and spends none.
	RepairEnrollmentID string `json:"repairEnrollmentId,omitempty"`
}

// StartBankLinkResponse carries what Teller Connect needs.
type StartBankLinkResponse struct {
	ApplicationID string `json:"applicationId"`
	Environment   string `json:"environment"`
	// Nonce is single-use and expires; Teller signs it into its answer.
	Nonce string `json:"nonce"`
}

// CompleteBankLinkRequest hands the server what Teller Connect returned.
type CompleteBankLinkRequest struct {
	BankWorkspace
	Nonce        string   `json:"nonce"`
	AccessToken  string   `json:"accessToken"`
	TellerUserID string   `json:"tellerUserId"`
	EnrollmentID string   `json:"enrollmentId"`
	Institution  string   `json:"institution"`
	Signatures   []string `json:"signatures"`
}

// CompleteBankLinkResponse describes the linked connection.
type CompleteBankLinkResponse struct {
	Connection BankConnection `json:"connection"`
}

// BankInboxItem is one sealed fetch waiting for the workspace's devices.
type BankInboxItem struct {
	ID           int64     `json:"id"`
	EnrollmentID string    `json:"enrollmentId"`
	Encapsulated []byte    `json:"encapsulated"`
	Ciphertext   []byte    `json:"ciphertext"`
	CreatedAt    time.Time `json:"createdAt"`
}

// PullBankInboxRequest asks for a workspace's waiting items.
type PullBankInboxRequest struct {
	BankWorkspace
}

// PullBankInboxResponse lists a workspace's waiting items, oldest first.
type PullBankInboxResponse struct {
	Items []BankInboxItem `json:"items,omitempty"`
}

// AckBankInboxRequest reports items a device has imported.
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
	// is new, for an account linked after its bank was connected. Importing it
	// again changes nothing that is already there.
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
