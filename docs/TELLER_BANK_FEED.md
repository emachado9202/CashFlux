# Bank feed through Teller — spec (draft for owner approval)

Status: **draft, 2026-12-13.** Nothing is built until the owner approves this document.

## Goal

Each person in the household links a CashFlux account to its real bank account once. From then on, the
bank's transactions arrive by themselves, already categorized. The dashboard always reflects the day's
spending without anyone importing files.

## Owner decisions (2026-12-13)

| Question | Decision |
|---|---|
| Provider | **Teller**, development environment: free, real bank data, 100 enrollments in total |
| Freshness | **Updates by itself.** The server keeps fetching in the background, even when no app is open. |
| Pending purchases | **Shown as pending.** They update when the bank posts them and disappear if the bank drops them. |
| How new rows enter | **Directly, with a notice** ("12 new bank transactions"), categorized by the household's rules |
| Existing history | **Bring everything the bank offers and drop duplicates** |

## Constraint: end-to-end encryption

Synced data is encrypted on the device with the household's keys. The server cannot read it and
cannot write records into it (`docs/SYNC_PRIVACY_REVIEW.md`, `internal/server/blobsync.go`). The design
keeps that promise for stored data:

- The server talks to Teller, because Teller requires an mTLS client certificate and a browser
  cannot present one.
- Fetched transactions are **sealed right away** with HPKE (X25519) to the public keys of the
  workspace's members (`docs/SHARED_WORKSPACES.md`, account key pairs). The server stores only the
  sealed items, in a **bank inbox**, and cannot read them afterwards.
- An unlocked app opens the inbox, writes the rows into the dataset as normal record changes, and
  acknowledges them. Sync then carries them to every other device.

**Privacy change to accept:** bank data is in the server's memory in plaintext for the moment of each
fetch. The Teller access tokens are stored on the server, encrypted under the server master key, as
the OpenAI keys are today (`ai_keys`). `docs/SYNC_PRIVACY_REVIEW.md` is updated to say so.

"Updates by itself" means the server always has the latest bank data waiting, so the app shows it the
moment it opens, with no wait on the bank. The data becomes part of the budget when any household
device opens and unlocks.

## Flow

1. **Link.**
   1. In Settings → Bank connections, a person taps *Connect a bank*.
   2. The server issues a one-time nonce, and Teller Connect opens.
   3. On success, the app sends `accessToken`, `enrollment.id` and the signatures to the server.
   4. The server verifies the Ed25519 signature (nonce, token, user, enrollment, environment) and
      stores the enrollment for that workspace.
2. **Map accounts.**
   1. The server lists the enrollment's accounts: name, type, last four digits, currency.
   2. For each one, the person picks an existing CashFlux account (matched by institution and last
      four digits when possible), creates a new one, or skips it.
   3. The household member who owns the account is set as usual.
3. **First pull.** The server fetches the full history Teller offers plus the current balances, seals
   them and puts them in the inbox. The app imports them (see Import rules).
4. **Ongoing.**
   - The server polls every linked enrollment every 4 hours.
   - It also reacts to Teller's `transactions.processed` webhook, which is HMAC-verified and rejected
     when older than 3 minutes.
   - Each poll asks for the last **10 days**, because pending rows can change date or ID when they
     post. Only new or changed rows go into the inbox.
5. **While the app is open.** It checks the inbox at unlock, every 15 minutes, and on *Refresh now*.
6. **Reconnect.**
   - When Teller answers `enrollment.disconnected.*` (by API error or webhook), the connection shows
     *Needs you to sign in again*.
   - *Fix it* reopens Teller Connect with the same `enrollmentId`. That repairs the enrollment
     without spending one of the 100.
7. **Disconnect.** Calls Teller `DELETE /accounts`, then deletes the stored token and the inbox items.
   The transactions already imported stay.

## Data model (client, `internal/domain`)

- `Account.BankLink` (optional, typed):
  - `Provider` (`teller`)
  - `EnrollmentID`
  - `ExternalAccountID` (`acc_…`)
  - `LinkedAt`

  It holds only facts fixed at linking. A last-import time or connection status on the synced
  account would be rewritten by every device on every import and raise a sync conflict each time,
  so the server reports those (`ListConnections`).
- `Transaction.ExternalID`: the provider's transaction ID (`txn_…`).
- `Transaction.Pending` (bool): kept apart from `Cleared`, which stays the user's reconciliation mark.
- `TxnSource`: new value `bank_feed`.
- **Deterministic record ID:** a bank row's CashFlux ID is derived from provider + `ExternalID`. If both
  spouses' devices import the same purchase before syncing, they produce the same record, and the
  per-record merge collapses it instead of duplicating it. This needs its own two-device test.
- **Older clients:** an older client must keep fields it does not know through a field-level merge,
  not drop them. Verify this before shipping; if it is not true, bump the sync version.

## Import rules (client)

1. Amounts are parsed from Teller's decimal strings straight to minor units, never through a float.
2. **Signs:** a deposit or refund increases a bank account. On a credit card, a purchase increases
   the amount owed, under the debt convention in `LiabilitySign`. Teller does not document its sign
   convention, so it is **verified in the sandbox** before the mapping is written.
3. **Match order:**
   1. `ExternalID`: update the existing row. Pending turning to posted updates amount, date and status.
   2. Content: same account, date ±3 days, amount and normalized payee, through `staging.Stage` and
      `dedupe`. A match keeps the existing row and attaches the `ExternalID`, so historical OFX or
      CSV imports are not doubled.
   3. Otherwise a new row.
4. A pending row the bank no longer returns within the 10-day window is deleted. A row the user
   edited is kept and flagged for review instead.
5. Categorization runs the household's rules and workflows (`commitImportBatch`). Teller's own
   category is used only as a hint when no rule matches.
6. A user's edits to category, note, tags or split survive later updates of the same bank row. Only
   amount, date, status and the bank's description follow the bank.
7. **Balance anchor:** on the first pull, and whenever they drift, the opening balance (or a balance
   checkpoint) is set so that CashFlux's balance equals Teller's `ledger` balance. Any adjustment is
   shown and explained.
8. `liabconvert` must treat `bank_feed` rows as having a known sign, so they never put an account on
   hold.

## Server (`internal/server`)

- **Config:**
  - `CASHFLUX_SERVER_TELLER_APP_ID`
  - `CASHFLUX_SERVER_TELLER_ENV` (`sandbox` | `development`)
  - `CASHFLUX_SERVER_TELLER_CERT_FILE`, `CASHFLUX_SERVER_TELLER_KEY_FILE` (mounted read-only, mode 600)
  - `CASHFLUX_SERVER_TELLER_SIGNING_KEY` (verifies Connect signatures)
  - `CASHFLUX_SERVER_TELLER_WEBHOOK_SECRET`

  The feature is off when they are missing.
- **Additive schema migration (v25):** the old clients keep working.
  - `bank_enrollments`: workspace, enrollment id, encrypted token, institution, status, created by,
    `last_polled_at`.
  - `bank_accounts`: Teller account → workspace.
  - `bank_inbox`: workspace, sealed item per recipient, created at, acknowledged at.
  - Acknowledged items are purged after 7 days; unacknowledged ones after 60.
- **RPC `BankFeedService`:** `StartLink`, `CompleteLink`, `ListConnections`, `ListBankAccounts`,
  `PullInbox`, `AckInbox`, `RefreshNow`, `Disconnect`, `EnrollmentBudget`. Every method goes through
  the existing auth interceptor and `resolveWorkspaceScope`. Any member with write access to the
  workspace can link or refresh, so both spouses see and maintain the same connections.
- **Background poller:** a ticker in the server process, like `StartBlobCleanup`.
  - One enrollment at a time.
  - Backs off on 429.
  - Marks `needs_signin` on `enrollment.disconnected.*`.
  - Marks the account closed on 410.
- **Webhook:** `POST /v1/bankfeed/teller/webhook`, HMAC-verified, triggers a poll of that enrollment.
- **Logging:** structured `slog` with enrollment id and counts only. Never tokens, amounts or
  descriptions.

## Enrollment budget (100 in total, deletions do not refund)

- All development and automated tests run in Teller's **sandbox** (free, unlimited).
- Repairs always reuse `enrollmentId`.
- Settings shows "Bank connections used: N of 100".
- The server refuses to start a new link when fewer than 5 remain, unless the person confirms.

## UI (built last)

- **Settings → Bank connections:**
  - each bank's status ("Up to date · 10 min ago", "Needs you to sign in again");
  - Connect / Fix it / Refresh now / Disconnect;
  - the enrollment counter.
- **Account screen:** "Linked to Chase ••1234", last update, and a *Link to bank* action.
- **Transactions:** a "Pending" chip, a bank icon on imported rows, and a filter "From the bank".
- **Notice after import:** "12 new bank transactions, 9 categorized automatically." Links to the
  filtered list.
- **Dashboard:** gets nothing new. The existing widgets reflect the fresh data. The freshness label
  of a linked account comes from the server's last successful fetch.

## Build order (one feature per commit)

1. Sandbox check of signs and pending→posted behavior (throwaway script, findings recorded here).
2. `internal/domain` fields + `internal/bankfeed` pure package:
   - Teller JSON → domain rows;
   - sign mapping;
   - deterministic IDs;
   - match/merge/pending-expiry logic;
   - table-driven tests.
3. Store persistence + export/import round-trip of the new fields.
4. Server:
   - config;
   - schema v25;
   - Teller client (mTLS);
   - link with nonce and signature;
   - inbox sealing;
   - poller;
   - webhook;
   - tests against a fake Teller.
5. Client state: pull → import → ack, plus the two-device duplicate test.
6. UI screens.
7. Privacy doc update, deploy docs (cert mount on the droplet), release.

## What the owner provides

1. A Teller account at teller.io (developer, free) with an application.
2. From the Teller dashboard:
   - Application ID;
   - the client certificate and private key (`certificate.pem`, `private_key.pem`);
   - Token Signing Key;
   - webhook signing secret, with the webhook URL `https://cash.emachado.ai/v1/bankfeed/teller/webhook`.
3. The secrets go only to the droplet (`/etc/cashflux/`). They never go in the repo or the chat.
4. The list of banks and cards, to confirm Teller supports each one.

## Out of scope for v1

Plaid or SimpleFIN fallback (the provider interface leaves room for it), investment accounts,
push notifications to the phone, and Teller production (paid, KYB).
