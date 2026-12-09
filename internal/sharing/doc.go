// SPDX-License-Identifier: MIT

// Package sharing implements the cryptography for shared workspaces: two
// accounts on one sync server working on the same workspace without the
// server ever seeing plaintext or being able to substitute keys.
//
// It builds on internal/keyring. The workspace key is the keyring's random
// Workspace Data Key (WDK); this package adds four things around it.
//
//   - Account keys. Every account has an Ed25519 signing key and an X25519
//     KEM key (AccountKeys). MarshalPrivate produces a fixed, versioned
//     bundle the client encrypts with the passcode cryptobox before
//     uploading; this package does no passcode derivation.
//   - Member wraps. The owner seals the WDK (key ID, version and material)
//     to a member's KEM key with HPKE base mode and signs the result with
//     the owner's Ed25519 key (SealMemberWrap). Base-mode HPKE alone does
//     not authenticate a sender, so the member verifies the signature
//     against the owner signing key it pinned at join time BEFORE opening
//     anything (OpenMemberWrap). The canonical WrapContext — server,
//     owner, workspace, member and key version — is bound into both the
//     HPKE info and the signed message, so a wrap moved to another member,
//     workspace, owner or version fails.
//   - Invitations. An invite link carries a public token (the server stores
//     its SHA-256) and a secret in the URL fragment, which browsers never
//     send to a server. Both sides prove their public keys to each other
//     with HMAC-SHA256 keyed by that secret under distinct domain labels
//     (OwnerProof, InviteeProof), so a server that relays the invitation
//     cannot swap either party's keys.
//   - Payload envelopes. Sync payloads are sealed with AES-256-GCM under a
//     purpose-specific HKDF subkey of the WDK (SealPayload). The envelope
//     starts with the marker "\x00cf2\x00", distinct from the passcode
//     cryptobox "\x00cf1\x00", and names the key version and key ID so a
//     reader can pick the right key after rotation (OpenPayload). The
//     authenticated data binds the server, owner, workspace and purpose.
//     Blobs use a nonce derived from the authenticated data and the
//     plaintext, so identical attachments produce identical envelopes
//     within one workspace and key version and stay content-addressable.
//
// Threat model. The server is untrusted for confidentiality and for key
// distribution: it relays account public keys, invites and wraps, and could
// try to substitute any of them. It cannot, as long as the invite secret
// stays out of its reach and members pin the owner signing key. It still
// learns metadata (who shares with whom, sizes, timing, key versions, and
// which blobs are equal within a workspace). A removed member keeps
// whatever they already decrypted; rotation only protects new data.
//
// The package is pure Go with no syscall/js and no global state. It logs
// nothing. Callers should Destroy account keys and workspace keys when
// locking.
package sharing
