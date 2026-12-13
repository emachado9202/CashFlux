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
const InboxVersion = 1

// ErrInboxVersion is returned for a payload written by a newer format.
var ErrInboxVersion = errors.New("bankfeed: inbox item uses a newer format")

// AccountFetch is what one fetch returned for one bank account.
type AccountFetch struct {
	Account      TellerAccount       `json:"account"`
	Transactions []TellerTransaction `json:"transactions,omitempty"`
	// Balance is nil when the bank gave none.
	Balance *TellerBalance `json:"balance,omitempty"`
	// Closed is true when the bank reports the account closed.
	Closed bool `json:"closed,omitempty"`
}

// InboxPayload is one fetch of one bank login, as the server seals it for the
// household's devices.
type InboxPayload struct {
	Version      int    `json:"version"`
	EnrollmentID string `json:"enrollmentId"`
	Institution  string `json:"institution,omitempty"`
	// From and To bound the days fetched, inclusive. A zero From means the
	// bank's full history.
	From      time.Time      `json:"from,omitempty"`
	To        time.Time      `json:"to"`
	FetchedAt time.Time      `json:"fetchedAt"`
	Accounts  []AccountFetch `json:"accounts"`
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
