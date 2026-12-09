# Shared workspaces — specification (fork-only)

Status: **approved by the owner (2026-12-09)**. All four phases ship together in one deploy.

## Goal

Two people with **separate accounts** (own login, passkey and App Lock passcode) work on the
**same household workspace** on one self-hosted server. Both can add, edit and delete
everything, the server never sees plaintext, and every change records who made it.

## Scope

In scope:

- **Roles:** `owner` (the creator) and `editor`. There is no viewer role.
- Inviting a person who has no account yet, even while public registration is closed.
- Migrating an existing single-account workspace into a shared one without data loss.
- Removing a member, which rotates the workspace key.
- Attributing each change to the member who made it.

Out of scope:

- Viewer role.
- Per-record permissions.
- Transferring ownership.
- More than one owner.
- Sharing across servers.
- Upstream contribution.

## Current state

The facts this design builds on are listed below with their sources.

- **Sync encryption:** every server-bound payload is AES-GCM-256 under a key derived by PBKDF2
  (600k) from the account's App Lock passcode. That covers v1 datasets, v2 batches and snapshots,
  and attachment blobs (`internal/app/datasetcrypto.go`, `artifactcrypto.go`,
  `sync_v2_adapter.go`). Another account therefore cannot read it, and all of one account's
  devices must share that passcode.
- **Server scoping:** every server row is keyed by the caller's `user_id`, including v1
  `workspaces` and `snapshots`, v2 `change_log`, `ws_head`, `ws_snapshot` and `keyring`, and
  blobs. Authorization is spread over about 15 call sites; there is no single choke point.
  Workspace IDs are unique only per user.
- **Local keys:** `internal/keyring` already implements a random workspace key with wraps, HKDF
  subkeys and HPKE (X25519). Today it protects only local browser storage.
- **Accounts and invites:** accounts are created by open registration (off on this server) or by
  an admin. There is no invite flow; the `invite_codes` table is unused.

## Design

### 1. Keys

- **Workspace Sync Key (WSK).** Each workspace gets a random 256-bit key, versioned. Every sync
  payload is encrypted under it:
  - The new cryptobox algorithm is `AES-GCM-WSK`. Its envelope carries the workspace ID and key
    version instead of a salt.
  - The old `AES-GCM-PBKDF2` envelopes stay readable for migration.
  - Attachments use a WSK subkey. Deterministic-IV deduplication then works only within a
    workspace.
- **Account key pair.** Each account has an X25519 key pair.
  - The public key is stored on the server.
  - The private key is stored on the server wrapped under the account passcode (PBKDF2, as today),
    so a new device of the same account can fetch it.
  - On each device the private key is also kept in the at-rest keyring (`atrest`), so a passkey
    unlock reaches it too.
- **Member wraps.** For each member and each WSK version, the server stores
  `HPKE-Seal(member public key, WSK)`. A device unwraps its own wrap on unlock and caches the WSK
  in memory only.
- **Passcode change:** only the account's private-key wrap is rewritten. Workspace data is not
  re-encrypted. This replaces the full re-push that happens today.

### 2. Server

- **New tables (schema v23):**
  - `account_keys(user_id PK, public_key, wrapped_private_key, updated_at)`
  - `workspace_members(owner_user_id, workspace_id, member_user_id, role, added_by, created_at)`,
    with an index on `member_user_id`
  - `workspace_invites(token_hash PK, owner_user_id, workspace_id, created_by, created_at,
    expires_at, consumed_at, consumed_by, invitee_public_key, invitee_proof)`
  - `workspace_key_wraps(owner_user_id, workspace_id, member_user_id, key_version, wrapped_key,
    wrapped_by, created_at)`
  - `change_log.author_user_id`, a new column
- **Data stays owner-keyed.** Shared data stays stored under the owner's `user_id`, so no
  existing table is rebuilt. A shared workspace is addressed by the pair
  `(owner_user_id, workspace_id)`. Workspace requests gain an optional `OwnerUserID`; empty means
  the caller.
- **One choke point:**
  `ResolveWorkspaceAccess(callerID, ownerID, workspaceID, write) → (effectiveOwnerID, role)`.
  - It is called by every SyncService, BlobSync and blob handler.
  - The **effective owner** keys the storage, the storage quota, the entitlement and the watch.
  - The **caller** keys authentication, rate limits, AI usage, audit and attribution.
- **Fan-out:** BlobSync Watch is keyed by the effective owner, so all members wake together.
  SyncService publishes to every member.
- **New RPCs:**
  - `PutAccountKey` and `GetAccountKey`
  - `CreateInvite` and `ListMembers` (owner only)
  - `AcceptInvite`, which can register a new account in the same call even while registration is
    closed
  - `PutKeyWraps` and `GetMyKeyWraps`
  - `RemoveMember` (owner only)
- **Account deletion:**
  - Deleting a member removes only their memberships and wraps.
  - Deleting the owner deletes the shared workspace, after a warning that names its members.

### 3. Invitation flow

The server is never able to substitute keys.

1. The owner creates an invite and gets a link: `https://<host>/join#<token>.<secret>`.
   - The server stores only `sha256(token)`.
   - The `secret` sits after `#`, in the URL fragment, which browsers never send to the server.
2. The owner shares the link out of band, for example over WhatsApp.
3. The invitee opens the link and signs up. The account name and password are chosen there, and
   the invite token admits them. They set their passcode, and their device creates their key
   pair. The device then calls `AcceptInvite` with the token, the public key, and
   `HMAC(secret, public key)`.
4. The next time an owner device is online and unlocked, it does the following:
   - It sees the pending acceptance.
   - It checks the HMAC with the secret it kept locally, which rejects a key swapped by the server.
   - It seals the WSK to the invitee's public key and uploads the wrap.
   - It then marks the invite consumed.
5. The invitee's device fetches its wrap, unwraps the WSK and syncs.

Invites expire after 7 days and are single use. The owner can revoke a pending invite.

### 4. Removing a member

The owner removes a member. That deletes the membership and the member's wraps, which blocks any
further access on the server. The owner's device then does the following:

- It creates WSK version n+1.
- It wraps n+1 for the remaining members.
- It publishes a fresh snapshot under n+1.

From then on, new data uses n+1. Data the removed member already downloaded cannot be recalled;
the UI says so.

### 5. Migrating the existing workspace

The first time sharing is turned on for a workspace, the owner device does the following:

1. It creates the account key pair and WSK v1, and wraps WSK v1 for itself.
2. It publishes a full v2 snapshot and re-uploads attachments under the WSK.
3. Other devices of the same account then switch to the WSK when they unlock. Older
   passcode-encrypted batches remain readable through the legacy path.

The JSON export taken beforehand is the rollback.

### 6. Attribution

The server records `author_user_id` from the caller on every appended change. The client gets the
author per batch, and the UI shows "Added by <name>" where history is shown. A member's display
name comes from the account username.

### 7. UI (plain English)

- **Settings → Sharing:**
  - "Invite someone": create a link, copy it, see the pending invite.
  - The member list, with a Remove button.
  - A notice when an accepted invite is waiting for this device to finish ("Finishing setup for
    Ana…").
- **The `/join` page:** "You've been invited to <workspace> on <server>". It asks for a username,
  password and passcode, with an optional passkey.
- **Workspace switcher:** shared workspaces are labelled "Shared by <owner>".

## Delivery phases

Each phase is its own branch, tests and deploy.

1. **Keys.** Introduce the WSK and account key pair for a single account, with the new envelope
   and a migration of the existing workspace, behind a setting. No server membership yet; the
   server only stores account keys and the owner's wraps.
2. **Server membership.** Add the membership and invite tables, the
   `ResolveWorkspaceAccess` choke point, `OwnerUserID` on requests, fan-out and quota by owner.
   Native server tests cover each RPC with two users.
3. **Invitations.** Add the `/join` page, `AcceptInvite` with sign-up, HMAC-verified key wrapping
   by the owner device, and the Sharing settings UI. An end-to-end test drives two browsers
   through invite → accept → both edit.
4. **Removal, rotation and attribution.**

## Risks

- **Encryption migration of real data.** Mitigated by the JSON export first, by keeping old
  envelopes readable, and by doing phase 1 alone with a soak period before phase 2.
- **Multi-account sync conflicts.** These follow the device rules already fixed in
  `fix/sync-apply-remote-on-clean-client`; two people behave like two devices.
- **Divergence from upstream.** This is a large fork-only change, so future upstream merges will
  conflict in the sync, crypto and server layers.

## Revision 1 — design corrections (2026-12-09)

1. **Reuse upstream's key system.** The workspace key is the keyring package's random 256-bit
   Workspace Data Key (`internal/keyring`, "WDK"); there is no separate "WSK". Sync payloads are
   sealed with its HKDF subkeys and authenticated data. The server's existing per-workspace
   `keyring` table and its `GetKeyring`/`PutKeyring` RPCs keep storing the owner's own authenticated
   keyring blob.
2. **Authenticate both directions of the invitation.** The design above protected only the
   invitee's public key. A malicious server could still hand the invitee a key it knows. Now:
   - Every account has an **Ed25519 signing key** as well as an **X25519 KEM key**.
   - The invite link secret authenticates the owner's public keys to the invitee:
     `owner_proof = HMAC(secret, …)`, published with the invite.
   - The invitee pins the owner's signing key when joining.
   - Every member wrap is HPKE-sealed to the member's KEM key **and signed by the owner**. The
     member's device verifies the signature against the pinned key before opening the wrap.
   - Rotations are signed by the same pinned owner key.
   - Devices of the same account share the account's private keys through a bundle that the
     server stores encrypted under the account passcode. The server cannot forge it.

## Contract (frozen for parallel work)

### Pure-Go package `internal/sharing` (no `syscall/js`)

- `GenerateAccountKeys() (*AccountKeys, error)`. `AccountKeys` holds the Ed25519 and X25519
  private keys. `Public() PublicKeys` returns `{SignPublic, KEMPublic []byte}`, and
  `Fingerprint()` gives a short display form.
- `(*AccountKeys).MarshalPrivate() []byte` and `UnmarshalAccountKeys([]byte)`. The client then
  encrypts these bytes with the existing passcode cryptobox, so the package does no PBKDF2.
- `WrapContext{ServerID, OwnerUserID, WorkspaceID, MemberUserID string; KeyVersion uint32}`,
  canonically encoded and bound into both the HPKE info and the signature.
- `SealMemberWrap(owner *AccountKeys, member PublicKeys, wk *keyring.WorkspaceKey, ctx WrapContext) ([]byte, error)`.
- `OpenMemberWrap(member *AccountKeys, ownerSign []byte, wrapped []byte, ctx WrapContext) (*keyring.WorkspaceKey, error)`.
  It verifies the signature before it opens anything.
- `NewInviteSecret() (token, secret string)`, `InviteLink(origin, token, secret) string` and
  `ParseInviteFragment(fragment) (token, secret string, err)`.
- `OwnerProof(secret, ownerPub PublicKeys, ownerUserID, workspaceID string) []byte` and
  `InviteeProof(secret, inviteePub PublicKeys, token string) []byte`, both HMAC-SHA256 with
  domain separation, plus constant-time `VerifyOwnerProof` and `VerifyInviteeProof`.
- `SealPayload(wk *keyring.WorkspaceKey, scope PayloadScope, plain []byte) ([]byte, error)` and
  `OpenPayload(keys func(version uint32) (*keyring.WorkspaceKey, error), scope PayloadScope, sealed []byte) ([]byte, error)`.
  - The envelope begins with the marker `"\x00cf2\x00"`.
  - `PayloadScope{ServerID, OwnerUserID, WorkspaceID, Purpose}` is bound as authenticated data.
    `Purpose` is "batch", "snapshot" or "blob".
  - `IsSharedEnvelope([]byte) bool` distinguishes it from the existing `cf1` passcode envelopes,
    which stay readable.
  - Blobs keep content-addressed deduplication within one workspace: the nonce is derived from
    the plaintext under a blob subkey.

### Server

**Schema v23.** All new tables are additive:

```sql
account_keys(user_id TEXT PRIMARY KEY, sign_public BLOB NOT NULL, kem_public BLOB NOT NULL,
  private_bundle BLOB NOT NULL, version INTEGER NOT NULL, updated_at TEXT NOT NULL)
workspace_members(owner_user_id TEXT, workspace_id TEXT, member_user_id TEXT,
  role TEXT NOT NULL CHECK(role IN ('owner','editor')), added_by TEXT, created_at TEXT,
  PRIMARY KEY(owner_user_id, workspace_id, member_user_id))      -- index on member_user_id
workspace_invites(token_hash TEXT PRIMARY KEY, owner_user_id TEXT, workspace_id TEXT,
  created_by TEXT, created_at TEXT, expires_at TEXT, owner_proof BLOB,
  accepted_user_id TEXT, accepted_at TEXT, invitee_sign_public BLOB, invitee_kem_public BLOB,
  invitee_proof BLOB, completed_at TEXT, revoked_at TEXT)
workspace_key_wraps(owner_user_id TEXT, workspace_id TEXT, member_user_id TEXT,
  key_version INTEGER, wrapped BLOB NOT NULL, wrapped_by TEXT, created_at TEXT,
  PRIMARY KEY(owner_user_id, workspace_id, member_user_id, key_version))
ALTER TABLE change_log ADD COLUMN author_user_id TEXT
```

- **Choke point.** `ResolveWorkspaceAccess(ctx, callerID, ownerID, workspaceID string, write bool) (effectiveOwnerID, role string, err)`.
  - An empty `ownerID` means the caller.
  - Otherwise the caller must be a member, and the effective owner is `ownerID`.
  - Every v2 BlobSync handler and both blob authorizers (gRPC and HTTP) use the effective owner
    for storage, quota, entitlement and the watch key.
  - The caller is still used for authentication, rate limits, AI usage and `author_user_id`.
  - v1 SyncService is unchanged: shared workspaces are v2-only.
- **Wire change.** Every BlobSync request (`AppendChanges`, `ListChanges`, `PutSnapshot`,
  `GetSnapshot`, `GetKeyring`, `PutKeyring`, `DeleteWorkspace`, `Watch`) and the blob
  upload/download requests gain `Owner string \`json:"owner,omitempty"\``.
  - `BlobChange` gains `AuthorUserID string \`json:"authorUserId,omitempty"\`` in `ListChanges`
    responses. The server always sets it from the caller and ignores client input.
  - `PutKeyring` and `DeleteWorkspace` on a shared workspace are owner-only.
- **New service `cashflux.v2.Sharing`.** All its RPCs are authenticated unless marked otherwise:
  - `PutAccountKeys{SignPublic, KEMPublic, PrivateBundle, ExpectedVersion}` →
    `{Version, Updated}`. This is compare-and-swap on the caller's own row.
  - `GetAccountKeys{UserID}` → `{Found, UserID, Username, SignPublic, KEMPublic, PrivateBundle, Version}`.
    An empty `UserID` means self, and only self receives `PrivateBundle`. Another user's
    public keys are returned only to someone who shares a workspace or invite with them.
  - `CreateInvite{Workspace, Token, OwnerProof, TTLSeconds}` → `{ExpiresAt}`. Owner only; the
    caller is the owner. The server stores `sha256(token)`. The TTL is capped at 7 days.
  - `GetInvite{Token}` → `{OwnerUserID, OwnerUsername, Workspace, OwnerSignPublic, OwnerKEMPublic, OwnerProof, ExpiresAt, Status}`.
    **Pre-auth** and rate limited. `Status` is one of pending, accepted, completed, expired or
    revoked.
  - `AcceptInvite{Token, InviteeSignPublic, InviteeKEMPublic, InviteeProof}` → `{OwnerUserID, Workspace}`.
    The invitee's account keys must already be published and match. It records acceptance and
    creates the membership with role `editor`. It is single use, and the owner cannot accept their
    own invite.
  - `ListPendingAcceptances{Workspace}` → `{Items[{TokenHash, MemberUserID, MemberUsername, InviteeSignPublic, InviteeKEMPublic, InviteeProof}]}`.
    Owner only.
  - `PutKeyWraps{Workspace, Wraps[{MemberUserID, KeyVersion, Wrapped}], CompleteTokenHash}` → `{}`.
    Owner only. Every `MemberUserID` must be a member. `CompleteTokenHash` marks that invite
    completed.
  - `GetMyKeyWraps{Owner, Workspace}` → `{Wraps[{KeyVersion, Wrapped, WrappedBy}], OwnerSignPublic}`.
  - `ListMembers{Owner, Workspace}` → `{Members[{UserID, Username, Role, HasCurrentWrap}]}`.
    Any member may call it.
  - `RemoveMember{Workspace, MemberUserID}` → `{}`. Owner only. It deletes the membership and
    the member's wraps, and cannot remove the owner.
  - `RevokeInvite{Workspace, TokenHash}` → `{}`. Owner only.
  - `ListSharedWorkspaces{}` → `{Items[{OwnerUserID, OwnerUsername, Workspace, Role}]}`. These
    are the workspaces the caller is a member of but does not own.
- **AuthService: `RegisterWithInvite{Token, Username, Password, DeviceLabel}`.** It is
  **pre-auth**, works even when `REGISTRATION_OPEN=false`, and needs a pending, unexpired invite.
  It creates the local account with role `member` and returns exactly what `Register` returns. It
  binds the invite to that account in the same transaction, so one link admits exactly one
  account and only that account may call `AcceptInvite`. It uses the same password policy and rate
  limits as `Register`.
- **Account deletion.** Deleting a member removes their memberships, wraps and pending
  acceptances. Deleting an owner removes the members' access to the owner's workspaces, which
  the existing per-user delete already does for the data.

## Revision 2 — security review (2026-12-09)

- **Invites:** tokens must be at least 22 URL-safe characters (128 bits). An owner can have at most
  20 pending invites. Invite sign-up and lookup are rate limited per client address (behind the
  trusted proxies) and per token.
- **Keyring:** `GetKeyring` is owner-only. Members get the workspace key only through their wraps.
- **Billing:** the owner pays. Member calls on a shared workspace check the owner's plan, not the
  member's.
- **Removal:** deleting a workspace or removing a member cuts access immediately. That covers the
  watch stream, key visibility and every sharing row.
- **Account keys:** replaced versions are kept in `account_keys_history`. After 32 versions,
  further replacements are refused.
- **Open item:** payloads aren't bound to their sequence position, so the server could reorder or
  replay batches within one key version. A later change will bind `seq` or a snapshot generation
  into the envelope.
