// SPDX-License-Identifier: MIT

// Package sharedws orchestrates shared workspaces on the client: the account
// key lifecycle, the workspace key chain an account holds for each shared
// workspace, the owner's invite and approval steps, the invitee's join steps,
// member removal with key rotation, and the choice between the legacy
// passcode envelope (cf1) and the shared envelope (cf2) for sync payloads.
//
// It is pure Go with no syscall/js: every network call goes through the RPC
// interface and every passcode operation through Sealer, so the whole flow is
// exercised by native tests with fakes. The cryptography itself lives in
// internal/sharing; this package decides when and with what to call it.
//
// Trust rules the package enforces:
//
//   - A member opens wraps only with the owner signing key it pinned when it
//     joined (verified against the invite secret), never with a key the
//     server hands out later.
//   - An owner device opens its own self-wraps with its own signing key.
//   - The account private bundle is bound to the server and user it belongs
//     to, so a server cannot hand one account another account's bundle.
//   - An account bundle that exists but does not open is an error, never a
//     reason to generate new keys: regenerating would orphan every wrap.
package sharedws
