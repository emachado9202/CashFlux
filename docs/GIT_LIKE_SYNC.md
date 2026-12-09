# Git-like sync — spec

Status: **approved by the owner (2026-12-09)**: "it must work like git: pull, resolve specific
conflicts showing, like VS Code's git, which one it is and choose which to keep, then push."
It ships together with shared workspaces.

## Why

On 2026-12-09 a device that had been offline since the previous evening came online. It published
its old **whole copy** as the winner, and the owner's PC adopted it. About 3 hours of accounts and
categories vanished from every device, and the data had to be recovered from the Litestream backup.

The root cause is that the engine still treats a whole copy as a unit that can "win":
- "client-first" protection publishes the local copy over the server copy;
- `EnqueueSnapshot` uploads a whole copy after an import or an untracked change;
- the conflict dialog only offers whole-copy choices ("keep this device", "use server").

No device may assume its data is the correct data.

## Model (git terms)

| Git | CashFlux |
|---|---|
| repository | one workspace (owner + workspace ID) |
| commit | one `ChangeBatch` of record changes (`store.RecordChange{Table, ID, Before, After}`) |
| remote history | the server change log: gap-free `seq`, assigned by the server |
| `HEAD` of a device | `cursor.AppliedSeq` plus the **base copy**: the materialized dataset at that seq, stored locally and encrypted at rest |
| working tree / staged commits | the local dataset plus the outbox (local commits not yet pushed) |
| `git pull --rebase` | fetch batches after `AppliedSeq`, apply them under the local commits, replay local commits on top |
| merge conflict | the **same record** changed on both sides with incompatible fields |
| `git push` | append the local commits with `ExpectedHead = AppliedSeq`; rejected if the head moved, so the device pulls again |
| clone | a new device downloads the newest snapshot plus the changes after it |

## Rules

1. **Never publish a whole copy as a winner.**
   - Snapshots are compaction artifacts only. They summarize history that is already in the log.
   - A device may upload a snapshot only when its outbox is empty and `AppliedSeq == head`, so the
     snapshot equals the server state.
   - The "client-first" and "keep local whole copy" paths are removed.
2. **Every local change is a record commit.** Edits, imports, restores and AI actions produce
   record changes. Each change carries the before-image the device saw (its base) and the
   after-image.
   - An import, or a change that was not captured, is turned into commits by diffing the local
     dataset against the **base copy**, never by uploading the whole copy.
3. **Pull before push.** A push carries `ExpectedHead`.
   - The server rejects the append with `Aborted` / `FailedPrecondition` "head moved" when its head
     is not equal to `ExpectedHead`.
   - The device then pulls, rebases and retries, with bounded retries and backoff.
4. **Three-way merge per record, then per field.** For each remote change to a key that also has a
   local unpushed change:
   - `base` is the local change's `Before`, `ours` is the local `After`, and `theirs` is the remote
     `After`.
   - Rows are JSON objects. Compare them field by field, and merge automatically when each field
     changed on only one side, or changed identically on both.
   - **Conflict** means the same field changed differently on each side, or delete vs edit, or
     create vs create of the same ID with different content.
   - Remote changes to keys with no local change apply directly (fast-forward).
   - Local commits whose keys don't collide are replayed unchanged.
5. **Conflicts are per record and do not block everything.**
   - Conflicting records are held in a **conflict set**, encrypted at rest, with `base`, `ours`,
     `theirs` and the remote seq for each.
   - All other records keep syncing.
   - The device does **not** push its local commits for a held key until the user resolves it.
   - Until resolution, the local value (`ours`) stays visible in the app, marked as conflicted.
6. **Resolution** (VS Code style).
   - For each conflicted record the user chooses one of:
     - **Keep this device's version** (accept current);
     - **Keep the incoming version** (accept incoming);
     - **Choose per field**;
     - for creates with the same ID, **Keep both** (the local one gets a new ID).
   - The result becomes a new local commit whose `Before` is `theirs`, so it applies cleanly on top
     of the remote change, and it is pushed normally.
   - Bulk actions are available: "Keep all of this device's" and "Keep all incoming".
7. **Stale device returns** (the incident case). It has an old `AppliedSeq`.
   - It pulls every batch since then and fast-forwards each key it didn't touch.
   - It replays only its own unpushed commits. With none, it just catches up, and nothing it holds
     is uploaded.
8. **New device (clone).**
   - It downloads the newest snapshot plus the changes after it, and that becomes its base copy.
   - Local data created before the first sync, such as the default empty household, is never
     uploaded. It is discarded if it is the untouched default. Otherwise the user is asked whether
     to add it, and each record is offered as a commit.
9. **Unique IDs.** Rows created on a device get globally unique IDs.
   - The `ae-N` activity counter collides across devices, so new activity IDs must be
     device-prefixed or random.
   - Rows that are by nature per device are excluded from sync: the device preference fields
     already listed in `internal/sharedws/deviceprefs.go`, and the undo journal.
10. **Undo and Activity.** Applying remote commits never creates local undo steps or Activity rows
    (this keeps the SW4 baseline rebase). Activity rows that a device writes for its own edits are
    ordinary records, with unique IDs.
11. **Determinism.** The merge is a pure function with no `syscall/js`:
    `Merge(base, ours, theirs) → (merged, conflicts)`. It is table-driven tested, and the same
    inputs always give the same output.

## Server change (additive)

- `AppendChangesRequest` gains `ExpectedHead int64 \`json:"expectedHead,omitempty"\``.
  - When it is non-zero, or when the new field `RequireHead bool` is set to allow an expected head
    of 0, the append happens in the same transaction only if the current head equals
    `ExpectedHead`.
  - Otherwise the server returns `FailedPrecondition` with the reason `head-moved` and the current
    head.
  - Old clients that don't send it keep today's behavior.
- A snapshot upload (`PutSnapshot`) is accepted only with `CoversSeq == head`, as today. The client
  also never uploads unless it is clean.

## UI

- **Sync status:** "Up to date", "Syncing…", or "N items need your decision" (a calm amber badge,
  never a blocking modal).
- **Conflicts screen** (route `/sync/conflicts`, also reachable from the badge and from
  Settings → Data):
  - A list of conflicted records grouped by type (Accounts, Categories, Transactions…). Each row
    shows the record's display name, when each side changed it, and which device or person did it.
  - A detail pane modeled on VS Code's merge editor. There are two columns, **This device** and
    **Incoming** (the device name or person), plus a **Result** row. The fields that differ are
    highlighted, and unchanged fields are collapsed.
  - Buttons: **Keep this device's**, **Keep incoming**, per-field radio choices, and **Keep both**
    for duplicate creates.
  - Bulk actions sit at the top. Plain English throughout; a delete-vs-edit conflict reads, for
    example, "You deleted this on this device; it was changed on Erick's iPhone".
- The old whole-copy dialog and the "sync conflict archives" whole-copy choices are removed.
  Existing archives stay downloadable for safety.

## Migration

- On first run of the new engine, a device marks its current local dataset as its base copy,
  **only if** its stored hash matches `LastSyncedHash` (clean). In that case it pulls normally.
- A device that is dirty or unknown does **not** upload. It:
  1. downloads the server state (newest snapshot plus the changes after it) as the base;
  2. diffs its local dataset against that base;
  3. turns each difference into a local commit;
  4. runs the normal merge, so its differences become fast-forwards or conflicts. Nothing is
     overwritten silently.
- Whole-copy `snapshot` batches already in the log are treated as "the server state at that seq"
  for clone and rebase purposes.

## Test plan

**Native table-driven tests:**
- Field merge: disjoint fields, same field changed to the same value, same field changed
  differently, delete vs edit, edit vs delete, create vs create with the same and with different
  content, nested JSON objects and arrays (arrays compared as whole values).
- Engine scenarios, using a two- and three-device harness:
  - a stale device returning with no edits, which must upload nothing and end with newer data;
  - a stale device with edits to keys nobody else touched, which merges automatically;
  - a stale device editing a key someone else also edited, which produces a conflict for that key
    only while the rest syncs;
  - an incident replay: device B offline for a day while A adds 9 accounts and 22 categories, then
    B comes online, and A's data must survive on every device;
  - an import on one device, which becomes record commits;
  - a push racing another push, where `head-moved` triggers a re-pull and the retry succeeds;
  - a new device cloning, where its default empty household is not uploaded;
  - resolution with each choice, after which the result is pushed and the other device converges.
- Server tests: `ExpectedHead` accepted and rejected, plus the old-client path.

**Wasm and e2e:**
- Two browsers with the same account: edit different records offline on both, reconnect, and both
  have everything.
- Edit the same field on both: the conflict screen shows both values; choose incoming; both
  converge.
- The incident replay as an e2e test.
- The `shared_workspace` spec still passes.

## Out of scope

- Real-time collaborative editing inside one field. Text fields are compared as whole values.
- Branching or history browsing, beyond what the existing activity feed shows.
