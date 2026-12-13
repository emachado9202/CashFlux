// SPDX-License-Identifier: MIT

package bankfeed

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

// InboxVersion is the version of the inbox payload format.
//
// Version 2 is Plaid's change stream: each item carries what changed since
// the previous item of the same bank login, in order (Seq), or the login's
// whole current history (Full).
const InboxVersion = 2

// ErrInboxVersion is returned for a payload written by a newer format.
var ErrInboxVersion = errors.New("bankfeed: inbox item uses a newer format")

// InboxPayload is one sealed item of one bank login's change stream, as the
// server seals it for the household's devices.
//
// A device applies a login's items in Seq order. A Full item holds the
// login's whole current history and supersedes every earlier item: the
// server deletes older waiting items of the login when it stores one.
type InboxPayload struct {
	Version int `json:"version"`
	// EnrollmentID is the bank login the item belongs to (Plaid's item_id).
	EnrollmentID string `json:"enrollmentId"`
	Institution  string `json:"institution,omitempty"`
	// Seq orders a login's items; it only grows.
	Seq int64 `json:"seq"`
	// Full is true when the item is the login's whole current history rather
	// than the changes since the previous item.
	Full      bool      `json:"full,omitempty"`
	FetchedAt time.Time `json:"fetchedAt"`
	// Accounts are the login's accounts with their balances at FetchedAt.
	Accounts []BankAccountSnapshot `json:"accounts,omitempty"`
	// Added, Modified and Removed are Plaid's changes; an id is in at most one.
	Added    []PlaidTransaction   `json:"added,omitempty"`
	Modified []PlaidTransaction   `json:"modified,omitempty"`
	Removed  []RemovedTransaction `json:"removed,omitempty"`
}

// InboxKeyPair is a household's inbox key pair. The public key is published on
// the server, which seals every fetch to it; the private key lives only in the
// household's encrypted data, so only its devices can open what the server
// stores.
type InboxKeyPair struct {
	Private []byte `json:"private"`
	Public  []byte `json:"public"`
}

// GenerateInboxKeyPair creates a fresh X25519 inbox key pair.
func GenerateInboxKeyPair() (InboxKeyPair, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return InboxKeyPair{}, fmt.Errorf("bankfeed: inbox key: %w", err)
	}
	return InboxKeyPair{Private: priv.Bytes(), Public: priv.PublicKey().Bytes()}, nil
}

// inboxInfo binds a sealed item to its workspace, so an item cannot be moved
// to another workspace's inbox and still open.
func inboxInfo(ownerID, workspaceID string) []byte {
	return []byte("cashflux/bankfeed/inbox/v1\x00" + ownerID + "\x00" + workspaceID)
}

// SealInbox seals a payload to a workspace's inbox public key with HPKE.
func SealInbox(publicKey []byte, ownerID, workspaceID string, p InboxPayload) (encapsulated, ciphertext []byte, err error) {
	p.Version = InboxVersion
	plain, err := json.Marshal(p)
	if err != nil {
		return nil, nil, fmt.Errorf("bankfeed: encode inbox item: %w", err)
	}
	encapsulated, ciphertext, err = keyring.SealForDevice(publicKey, plain, inboxInfo(ownerID, workspaceID))
	if err != nil {
		return nil, nil, fmt.Errorf("bankfeed: seal inbox item: %w", err)
	}
	return encapsulated, ciphertext, nil
}

// OpenInbox opens an item sealed by SealInbox with the household's private key.
func OpenInbox(privateKey []byte, ownerID, workspaceID string, encapsulated, ciphertext []byte) (InboxPayload, error) {
	priv, err := keyring.ParsePairingPrivateKey(privateKey)
	if err != nil {
		return InboxPayload{}, fmt.Errorf("bankfeed: inbox private key: %w", err)
	}
	plain, err := keyring.OpenOnDevice(priv, encapsulated, ciphertext, inboxInfo(ownerID, workspaceID))
	if err != nil {
		return InboxPayload{}, fmt.Errorf("bankfeed: open inbox item: %w", err)
	}
	var p InboxPayload
	if err := json.Unmarshal(plain, &p); err != nil {
		return InboxPayload{}, fmt.Errorf("bankfeed: decode inbox item: %w", err)
	}
	if p.Version > InboxVersion {
		return InboxPayload{}, ErrInboxVersion
	}
	return p, nil
}
