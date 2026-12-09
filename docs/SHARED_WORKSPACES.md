# Shared workspaces — specification (fork-only)

Status: **draft for owner review**. No feature code lands before this is agreed.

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
