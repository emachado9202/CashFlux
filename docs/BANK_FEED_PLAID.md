# Bank feed: switching the provider from Teller to Plaid

Status: **approved 2026-12-13; steps 1–5 built on `agent/teller-bank-feed`, sandbox check pending** (see "Build order"). This document changes
[`TELLER_BANK_FEED.md`](./TELLER_BANK_FEED.md) only where the provider shows. Everything not
mentioned here stays as approved there.

## Why

Teller no longer offers sign-up: `teller.io/signup`, `/login` and `/dashboard` all return "Page
not found". The owner chose Plaid's **Trial plan**:

- free, with Transactions and up to 24 months of history;
- **10 bank logins ("Items") in total.** Removing one does not give it back, so the budget guard
  stays, with a limit of 10;
- open only to US and Canada teams created on or after 2026-04-15;
- while on Trial, Plaid waives the Chase security questionnaire.

## What stays exactly as built

- **Where the data lives.**
  - The server fetches and seals each result to the household's inbox key; it cannot read
    anything afterwards.
  - The private key stays in the encrypted dataset.
  - Devices import and acknowledge only after their changes have reached the server.
- **What the household sees.**
  - Deterministic record ids (`bank-plaid-<transaction_id>`).
  - Adopting rows typed by hand, collapsing duplicates, the balance anchor, pending purchases,
    the import notice.
  - Every screen in Settings → Cloud → Bank connections and in the account editor.
- **How the server works.**
  - The budget guard, repair without using a new login, the background poller (every 4 hours),
    the per-workspace scope.

## What changes

### 1. Connector (`internal/plaid`, replacing `internal/teller`)

- **Credentials.**
  - `client_id` and `secret` go in headers.
  - No client certificate, which removes the certificate mount from the droplet.
  - Base URLs: `https://sandbox.plaid.com` and `https://production.plaid.com`.
- **Calls used:**

  | Call | Use |
  |---|---|
  | `/link/token/create` | Opens a session in Plaid's bank sign-in window. |
  | `/item/public_token/exchange` | Gets the login's access token. |
  | `/transactions/sync` | Fetches the transaction changes. |
  | `/accounts/get` | Reads accounts and balances (free). |
  | `/item/remove` | Disconnects a login. |
  | `/webhook_verification_key/get` | Gets the key that checks Plaid's notices. |

- **Full history is asked for when linking**, with `transactions.days_requested = 730`. Plaid
  cannot add more history later without a new login.

### 2. Fetching: from a date window to Plaid's change stream

Plaid does not return "everything from date X". It returns **changes since a cursor**: rows
`added`, rows `modified`, and the ids of rows `removed`. So the server inbox changes as follows.

- **Every fetch starts from the cursor of the last fetch.**
  - Each login keeps its cursor on the server.
  - The server pages until `has_more` is false. If Plaid reports that data changed during
    paging, it starts the whole loop again from the saved cursor, as Plaid's docs require.
- **Each fetch with changes becomes one sealed item in order** (`seq` 1, 2, 3 …), instead of
  replacing the single waiting item.
  - A device applies the items in order and acknowledges up to the last one it applied.
  - Items are small: only what changed.
- **Full history** (an account linked later, a new inbox key, recovery): the server fetches again
  from an empty cursor.
  - The result is one complete item, marked *full*, which replaces every waiting item for that
    login.
  - This is the same guarantee as before: the newest waiting item always covers everything not
    yet imported.
- **Removals are now explicit.**
  - When a purchase posts, Plaid removes the pending row and adds the posted one with
    `pending_transaction_id`. The import uses that link directly, so a pending purchase keeps its
    category when it posts.
  - A removed row someone has worked on (note, split or attachment) is still kept for them to
    decide.
- **The first data is not immediate.**
  - Plaid first prepares the last 30 days, then the rest of the history.
  - The server waits for Plaid's notice (`SYNC_UPDATES_AVAILABLE`), or for its next check, before
    fetching.
  - The screen says "Getting your transactions for the first time".

### 3. Amounts and balances

- **Transactions.** Plaid documents that a positive amount is money leaving the account, so a
  purchase is negative in CashFlux. Its docs do not separately confirm that this holds for
  credit cards; **I will check it in the sandbox before going live.**
- **Credit card balances.** A positive `current` balance is the amount owed, as Plaid documents.
- **Category hint.** Plaid's own category (`personal_finance_category`) is used only when no
  household rule matches, as before.

### 4. Signing in to the bank

- **The window.** Plaid Link loads from `cdn.plaid.com` and opens in a frame over the page; for
  OAuth banks (Chase, Bank of America …) it opens the bank in a popup. The app is served with
  strict isolation headers, so Link runs in its own small page, `/bank-connect.html`. That page
  gets its own headers, allowing only `cdn.plaid.com` and Plaid's frames; the rest of the app
  keeps its protection. The page hands the result back to the app over a same-origin channel.
  This page is opened from the button click itself, so the browser does not block it.
- **Fixing a login.** A login that needs signing in again opens Link in "update mode" with that
  login's token. No new login is used, and the token does not change.
- **No redirect URL** is needed on a computer's browser. On a phone, OAuth banks need one
  registered in Plaid's dashboard (`https://cash.example.com/bank-connect.html`).

### 5. Plaid's notices (webhooks)

- **Route:** `POST /v1/bankfeed/plaid/webhook`.
- **Verification:** each notice is checked before it is used.
  - Its `Plaid-Verification` header carries a token signed with Plaid's ES256 key, fetched with
    `/webhook_verification_key/get` and cached by `kid`.
  - The token must be under 5 minutes old.
  - The SHA-256 of the body must match the hash inside the token.
- **Notices used:**
  - `SYNC_UPDATES_AVAILABLE`: fetch now.
  - `ITEM` `ERROR` with `ITEM_LOGIN_REQUIRED`: mark the login "Needs you to sign in again".
  - `PENDING_DISCONNECT`: say so ahead of time.
  - `USER_PERMISSION_REVOKED`: mark the login removed.
- **Fallback:** the 4-hour check still runs in case a notice is lost.

### 6. Server settings (droplet only, never in the repo or the chat)

```
CASHFLUX_SERVER_PLAID_CLIENT_ID=...
CASHFLUX_SERVER_PLAID_SECRET=...            # secret of the environment in use
CASHFLUX_SERVER_PLAID_ENV=sandbox           # production when going live
CASHFLUX_SERVER_PLAID_WEBHOOK_URL=https://cash.example.com/v1/bankfeed/plaid/webhook
CASHFLUX_SERVER_PLAID_POLL_INTERVAL=4h
```

`CASHFLUX_SERVER_MASTER_KEY` still encrypts the access tokens at rest.

### 7. Database

The Teller tables have never been released, so migration 25 is rewritten for Plaid instead of
adding a new one. It renames `enrollment` to `item` and adds `cursor`; `bank_inbox` gains `seq`
and `full`, and `import_floor` goes away. The client data model only gains the provider value
`plaid`.

## Build order

1. **Built.** Connector `internal/plaid` with tests against a fake server, and the webhook check.
2. **Built.** Server: change-stream inbox, rewritten migration 25, Link sessions, webhooks; tests.
3. **Built.** Pure package `internal/bankfeed`: Plaid mapping, explicit removals,
   `pending_transaction_id`; tests.
4. **Built.** Client: apply items in order (sync first, gap → full refetch), handle *full* items;
   Plaid categories matched to the household's; loans.
5. **Built.** Bank sign-in page `/bank-connect.html` with its headers, and wiring to the existing
   buttons. Not yet run in a browser.
6. Plaid sandbox test (`user_good` / `pass_good`): check signs, posting of pending purchases,
   repair, removals. Then the owner's 10 real logins.

The Teller code is removed so no dead code remains. It went in the commit that switched the
server and the inbox over (after steps 1 and 3 landed alongside it), not in step 1, so every
commit builds.

### Where the build refined this document

- **Ids keep their generic names.** `EnrollmentID` holds Plaid's `item_id` and the server
  tables keep their names (`bank_enrollments`, …); only the meaning changed.
- **The full flag's column is `is_full`**, because `full` is an SQL keyword.
- **Full items are guarded.** A full item is never sealed while Plaid still reports
  `NOT_READY`; it applies only to accounts it lists, and treats as removed only rows dated on
  or after the oldest row it holds for that account, so a history Plaid is still preparing
  never reads as rows gone.
- **A waiting stream stays bounded.** Past 200 waiting items, or one older than 60 days, the
  next poll fetches the whole history as one full item, which replaces what waited.
- **A key change refetches from scratch.** Installing a new inbox key drops what waited and
  resets every login's cursor; a poll that was running when the key changed is dropped. Who may
  change it is in "The inbox key" below.
- **CompleteLink can be repeated.** A session completed once answers again with the login it
  made, so a lost reply never costs one of the 10 logins.
- **Balances alone are worth an item.** The server keeps a keyed fingerprint of each login's
  accounts and balances (never the balances themselves) and seals an item when it changes.
- **A quiet login is still confirmed.** If 3 days pass without an item, the next poll seals one
  anyway, with the balances and no rows. Applying an item whose balance matches marks each
  account's balance as checked at the item's fetch time. A bank-fed account therefore never
  shows as out of date while the connection works; the shortest freshness window is 14 days.

## The inbox key

The server seals bank data to one public key per workspace. Whoever can change that key can read
up to 24 months of bank history, and a signed-in session alone does not show that its holder has
the household's data. So:

- **It is write-once while a bank is connected**, for every role. The same key again is accepted
  and changes nothing; another one is refused (`FailedPrecondition`, reason `BANK_KEY_MISMATCH`)
  and written to the audit log. A login that needs signing in again counts as connected. With no
  bank connected the key can be replaced, because there is no history to receive.
- **A bank is only linked to the key the device holds.** Starting and finishing a link, or a
  repair, send that public key. The server compares it with the registered one before it asks
  Plaid for anything, again before it exchanges the public token, and again in the transaction
  that stores the login. If the key changed during the exchange, the new login is removed at
  Plaid and kept only as a removed row, because Plaid still counts it.
- **An app that sends no key is refused** (`InvalidArgument`, reason `BANK_CLIENT_OUTDATED`): it is
  an older cached version. Reloading it fixes that. It is refused before the bank sign-in opens,
  so no login is used. Its imports from banks already connected keep working.
- **A device registers its key only after the key reached the server** with the rest of the
  encrypted data, so losing one device never loses the key.
- **Devices keep the pair the server registered.** Extra pairs, made by devices before they
  synced, are removed only once one of them is registered.

### When the household's data does not hold the key

The usual cause is restoring a backup made before the first bank was connected. A device that
still has the app open puts the key back by itself. Otherwise the bank feed stops, changes
nothing, and Settings → Cloud → Bank connections says so. Restoring a newer backup that holds the
key is enough. If there is none, the server's operator replaces the key:

1. In the app: Settings → Cloud → Bank connections → **Show the recovery code**. The app makes a
   key pair if the data holds none, syncs it, and shows its public key as a code starting `bk1.`.
2. Get the code from the household directly (read it off their screen, or confirm it by voice).
   It is not secret, but registering somebody else's code would give them the bank history.
3. On the server, with the same environment and data directory as the server itself:

   ```
   cashflux-server reset-bank-inbox-key                      # lists the workspaces with a bank feed
   cashflux-server reset-bank-inbox-key -owner <account id> -workspace <workspace id> -code <code>
   ```

   The server may keep running. The command waits up to 5 seconds for the database; if it says
   the database is locked, nothing was changed and it can be run again.
4. In the app: **Check now**. Every bank's whole history is fetched again for the new key.
   Importing it again changes nothing already there, and no bank login is used.

The command installs the new key in the transaction that removes the old one, drops the waiting
items and resets the cursors. It never leaves the workspace without a key: that would let whoever
calls first, a stolen session included, register theirs. That is why it needs the code.

If a session may have been stolen, revoke the account's sessions as well. The audit log shows
`bankfeed.inbox_key.replace_refused`, `bankfeed.link.key_refused` and `bankfeed.inbox_key.reset`.
