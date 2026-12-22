// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
)

// bankFeedServer is the part of the cashflux.v2.BankFeed service the import
// routine calls.
type bankFeedServer interface {
	Status(ctx context.Context, req backendrpc.BankFeedStatusRequest) (backendrpc.BankFeedStatusResponse, error)
	SetInboxKey(ctx context.Context, req backendrpc.SetBankInboxKeyRequest) (backendrpc.SetBankInboxKeyResponse, error)
	PullInbox(ctx context.Context, req backendrpc.PullBankInboxRequest) (backendrpc.PullBankInboxResponse, error)
	AckInbox(ctx context.Context, req backendrpc.AckBankInboxRequest) (backendrpc.AckBankInboxResponse, error)
	RefreshNow(ctx context.Context, req backendrpc.RefreshBankNowRequest) (backendrpc.RefreshBankNowResponse, error)
}

// bankBackfills holds the bank logins whose whole history must be fetched
// again, because an account was linked after another account of the same login
// had been imported. Each stays until the server confirms the request, so a
// failed call is retried on the next pass instead of losing the history.
type bankBackfills struct {
	mu      sync.Mutex
	pending map[string]bool
}

// add records a login to backfill.
func (b *bankBackfills) add(enrollmentID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = map[string]bool{}
	}
	b.pending[enrollmentID] = true
}

// list returns the logins waiting, sorted.
func (b *bankBackfills) list() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.pending))
	for id := range b.pending {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// done forgets a login once its backfill was asked for.
func (b *bankBackfills) done(enrollmentID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.pending, enrollmentID)
}

// bankGapRetry is how long a login waits before its whole history is asked for
// again after a gap: the server stores nothing while the bank is still
// preparing the history, so the first request can bring nothing.
const bankGapRetry = time.Hour

// bankGapRequests remembers the bank logins whose stream has a gap and whose
// whole history was asked for, so a pass does not ask again while the Full
// item is on its way. A login is forgotten once a Full item of it applies.
type bankGapRequests struct {
	mu    sync.Mutex
	asked map[string]time.Time
}

// due reports whether the login's whole history should be asked for now.
func (g *bankGapRequests) due(enrollmentID string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, ok := g.asked[enrollmentID]
	return !ok || now.Sub(at) >= bankGapRetry
}

// requested records that the login's whole history was asked for at now.
func (g *bankGapRequests) requested(enrollmentID string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.asked == nil {
		g.asked = map[string]time.Time{}
	}
	g.asked[enrollmentID] = now
}

// resolved forgets a login once a Full item of it applied.
func (g *bankGapRequests) resolved(enrollmentID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.asked, enrollmentID)
}

// bankFeedLedger is the household data the import routine reads and writes;
// *appstate.App implements it.
type bankFeedLedger interface {
	EnsureBankInboxKey(registered []byte) (bankfeed.InboxKeyPair, error)
	RestoreBankInboxKey(pair bankfeed.InboxKeyPair) error
	ApplyBankPayload(p bankfeed.InboxPayload) (appstate.BankImportResult, error)
	BankStreamPosition(enrollmentID string) (bankfeed.StreamPosition, error)
	RecordBankStreamPosition(enrollmentID string, seq int64) error
}

// bankKeyMemory keeps the key pair of the last pass that found the registered
// one, in memory only, while the app is open and unlocked. Restoring an older
// backup replaces the dataset, key included; the pass after it then puts the
// pair back instead of losing the bank feed. The pair belongs to one workspace
// of one account and never goes into another's data, even when the server names
// the same public key there: somebody else's workspace could claim it to be given
// the private half.
type bankKeyMemory struct {
	mu    sync.Mutex
	scope conflictcheckpoint.Scope
	pair  bankfeed.InboxKeyPair
}

func (m *bankKeyMemory) keep(scope conflictcheckpoint.Scope, pair bankfeed.InboxKeyPair) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scope, m.pair = scope, pair
}

// find returns the kept pair when it is scope's and has this public key.
func (m *bankKeyMemory) find(scope conflictcheckpoint.Scope, public []byte) (bankfeed.InboxKeyPair, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.scope != scope || len(m.pair.Public) == 0 || !bytes.Equal(m.pair.Public, public) {
		return bankfeed.InboxKeyPair{}, false
	}
	return m.pair, true
}

func (m *bankKeyMemory) forget() { m.keep(conflictcheckpoint.Scope{}, bankfeed.InboxKeyPair{}) }

// bankFeedRun is one pass of the bank import: it syncs, registers the
// household's inbox key when the server has none, opens what
// waits in the inbox, applies each login's items in Seq order into the
// household's data, and acknowledges an item only once the changes it caused
// are on the server. Until then the server keeps the item, and importing it
// again changes nothing, so a pass cut short loses nothing.
//
// How far each login's stream was applied is kept in the synced dataset
// (appstate.BankSeqPrefix), so a device skips what another device applied and
// notices an item it never received. A gap applies nothing more of the login
// and asks the server for its whole history as one Full item.
type bankFeedRun struct {
	server bankFeedServer
	ledger bankFeedLedger
	// synced runs a sync cycle and reports whether it pulled successfully. No
	// item is applied without one, so rows and stream positions another device
	// pushed are here first.
	synced func(context.Context) error
	// workspace addresses the workspace on the server. sealOwner is the user id
	// of its owner, which, with the workspace id, every item is sealed to.
	workspace backendrpc.BankWorkspace
	sealOwner string
	// saved waits until the local dataset is saved. An inbox key is saved on
	// its own, before anything is imported, so undoing an import never takes
	// the key with it.
	saved func(context.Context) error
	// pushed waits until every local change, a new key or the import included,
	// is on the server.
	pushed func(context.Context) error
	// backfills, when set, are asked for before the inbox is read.
	backfills *bankBackfills
	// gaps, when set, remembers the logins whose whole history a gap asked
	// for; without it every pass asks again.
	gaps *bankGapRequests
	// keys, when set, remembers the registered key pair of scope across a
	// restore.
	keys  *bankKeyMemory
	scope conflictcheckpoint.Scope
	// now is the clock for gaps; nil means time.Now.
	now func() time.Time
	log *slog.Logger
}

// bankFeedOutcome is what one pass did.
type bankFeedOutcome struct {
	Imports []appstate.BankImportResult
	Acked   int
	// Key is whether this data can open what the server seals.
	Key bankKeyState
}

// bankKeyState is whether the household's data holds the inbox key the server
// registered.
type bankKeyState int

const (
	// bankKeyUnknown: the pass ended before it could tell.
	bankKeyUnknown bankKeyState = iota
	// bankKeyFine: it does, or there is no connected bank that needs one.
	bankKeyFine
	// bankKeyNotHeld: it does not, so the pass stopped without touching
	// anything.
	bankKeyNotHeld
)

// inboxKey returns the key pair the server seals the workspace's items to, after
// a sync. It registers the household's when the server has none, and only once
// the pair is on the server with the rest of the household's data: a registered
// key cannot be replaced while a bank is connected, so one that lived on a single
// device would cost the bank feed if that device were lost.
//
// When the server registered a key this data does not hold it returns
// appstate.ErrBankInboxKeyNotHeld and makes none, unless replaceUnused is set and
// no bank is connected: nothing was ever sealed to that key, and the person is
// about to connect their first bank.
func (r bankFeedRun) inboxKey(ctx context.Context, status backendrpc.BankFeedStatusResponse, replaceUnused bool) (bankfeed.InboxKeyPair, error) {
	for attempt := 0; ; attempt++ {
		if status.HasInboxKey {
			key, err := r.registeredKey(status.InboxPublicKey)
			if err == nil {
				if err := r.saved(ctx); err != nil {
					return key, fmt.Errorf("save the bank inbox key: %w", err)
				}
				return key, nil
			}
			if !errors.Is(err, appstate.ErrBankInboxKeyNotHeld) || !replaceUnused || len(status.Connections) > 0 {
				return key, err
			}
		}
		key, err := r.ledger.EnsureBankInboxKey(nil)
		if err != nil {
			return key, err
		}
		if err := r.saved(ctx); err != nil {
			return key, fmt.Errorf("save the bank inbox key: %w", err)
		}
		if err := r.pushed(ctx); err != nil {
			return key, fmt.Errorf("the bank inbox key waits until it reaches the server: %w", err)
		}
		_, err = r.server.SetInboxKey(ctx, backendrpc.SetBankInboxKeyRequest{BankWorkspace: r.workspace, PublicKey: key.Public})
		if err == nil {
			r.remember(key)
			r.log.Info("bank inbox key registered")
			return key, nil
		}
		if attempt > 0 || !rpcprotocol.HasReason(err, backendrpc.BankErrKeyMismatch) {
			return key, fmt.Errorf("register the bank inbox key: %w", err)
		}
		// Another device registered its own first. Its pair is on the server by
		// now, so look again.
		if status, err = r.server.Status(ctx, backendrpc.BankFeedStatusRequest{BankWorkspace: r.workspace}); err != nil {
			return key, fmt.Errorf("read bank connections: %w", err)
		}
		if err := r.synced(ctx); err != nil {
			return key, fmt.Errorf("bank feed waits for sync: %w", err)
		}
	}
}

// registeredKey finds the registered pair in the dataset, putting it back when a
// restore took it out while the app was open.
func (r bankFeedRun) registeredKey(public []byte) (bankfeed.InboxKeyPair, error) {
	key, err := r.ledger.EnsureBankInboxKey(public)
	if errors.Is(err, appstate.ErrBankInboxKeyNotHeld) && r.keys != nil {
		if kept, ok := r.keys.find(r.scope, public); ok {
			if err := r.ledger.RestoreBankInboxKey(kept); err != nil {
				return key, err
			}
			key, err = r.ledger.EnsureBankInboxKey(public)
		}
	}
	if err == nil {
		r.remember(key)
	}
	return key, err
}

func (r bankFeedRun) remember(key bankfeed.InboxKeyPair) {
	if r.keys != nil {
		r.keys.keep(r.scope, key)
	}
}

// linkKey returns the public key to connect or repair a bank with. It is always
// the registered one and always one this data holds, so the server never seals
// the new bank's history to anybody else.
func (r bankFeedRun) linkKey(ctx context.Context) ([]byte, error) {
	status, err := r.server.Status(ctx, backendrpc.BankFeedStatusRequest{BankWorkspace: r.workspace})
	if err != nil {
		return nil, fmt.Errorf("read bank connections: %w", err)
	}
	if err := r.synced(ctx); err != nil {
		return nil, fmt.Errorf("bank feed waits for sync: %w", err)
	}
	key, err := r.inboxKey(ctx, status, true)
	if err != nil {
		return nil, err
	}
	return key.Public, nil
}

// recoveryCode returns the code that lets the server's operator register this
// household's key in place of one its data does not hold. The person asks for
// it; a pass never makes a key in that state. The pair is on the server with the
// rest of the data before the code is shown.
func (r bankFeedRun) recoveryCode(ctx context.Context) (string, error) {
	if err := r.synced(ctx); err != nil {
		return "", fmt.Errorf("bank feed waits for sync: %w", err)
	}
	key, err := r.ledger.EnsureBankInboxKey(nil)
	if err != nil {
		return "", err
	}
	if err := r.saved(ctx); err != nil {
		return "", fmt.Errorf("save the bank inbox key: %w", err)
	}
	if err := r.pushed(ctx); err != nil {
		return "", fmt.Errorf("the bank inbox key waits until it reaches the server: %w", err)
	}
	return bankfeed.KeyCode(key.Public), nil
}

// run does one pass. A workspace with no bank connections, or a server without
// the bank feed, is left alone: no key is made for a household that never links
// a bank.
func (r bankFeedRun) run(ctx context.Context) (bankFeedOutcome, error) {
	var out bankFeedOutcome
	status, err := r.server.Status(ctx, backendrpc.BankFeedStatusRequest{BankWorkspace: r.workspace})
	if err != nil {
		return out, fmt.Errorf("read bank connections: %w", err)
	}
	if !status.Enabled || len(status.Connections) == 0 {
		out.Key = bankKeyFine
		return out, nil
	}
	if err := r.synced(ctx); err != nil {
		return out, fmt.Errorf("bank feed waits for sync: %w", err)
	}
	key, err := r.inboxKey(ctx, status, false)
	if errors.Is(err, appstate.ErrBankInboxKeyNotHeld) {
		// Nothing waiting can be opened. It is not an error to retry or to
		// announce on every pass: the Bank connections card says what to do.
		out.Key = bankKeyNotHeld
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Key = bankKeyFine
	if !status.HasInboxKey {
		// The server skips fetching while it has no key.
		if _, err := r.server.RefreshNow(ctx, backendrpc.RefreshBankNowRequest{BankWorkspace: r.workspace}); err != nil {
			r.log.Warn("bank refresh after registering the inbox key failed", "err", err)
		}
	}
	r.requestBackfills(ctx)
	pulled, err := r.server.PullInbox(ctx, backendrpc.PullBankInboxRequest{BankWorkspace: r.workspace})
	if err != nil {
		return out, fmt.Errorf("read the bank inbox: %w", err)
	}
	var done []int64
	var applyErr error
	applied := map[string]int64{}
	for _, stream := range r.openStreams(key, pulled.Items) {
		reached, ids, err := r.applyStream(ctx, stream, &out)
		done = append(done, ids...)
		if err != nil {
			applyErr = errors.Join(applyErr, err)
		}
		if reached > 0 {
			applied[stream.enrollmentID] = reached
		}
	}
	if len(done) == 0 {
		return out, applyErr
	}
	if len(applied) > 0 {
		// The import is saved on its own first, so it undoes as one step and
		// the positions below, saved apart, stay out of undo.
		if err := r.saved(ctx); err != nil {
			return out, errors.Join(applyErr, fmt.Errorf("save the bank import: %w", err))
		}
		for _, enrollmentID := range sortedKeys(applied) {
			if err := r.ledger.RecordBankStreamPosition(enrollmentID, applied[enrollmentID]); err != nil {
				return out, errors.Join(applyErr, fmt.Errorf("record how far the bank items were applied: %w", err))
			}
		}
	}
	if err := r.pushed(ctx); err != nil {
		return out, errors.Join(applyErr, fmt.Errorf("bank items kept until this device's changes reach the server: %w", err))
	}
	acked, err := r.server.AckInbox(ctx, backendrpc.AckBankInboxRequest{BankWorkspace: r.workspace, IDs: done})
	if err != nil {
		return out, errors.Join(applyErr, fmt.Errorf("acknowledge bank items: %w", err))
	}
	out.Acked = acked.Acked
	r.log.Info("bank feed pass done", "items", len(pulled.Items), "imported", len(out.Imports), "acked", out.Acked)
	return out, applyErr
}

// bankStreamItem is one opened inbox item.
type bankStreamItem struct {
	id      int64
	payload bankfeed.InboxPayload
}

// bankStream is one login's opened items, in Seq order.
type bankStream struct {
	enrollmentID string
	items        []bankStreamItem
}

// openStreams opens the pulled items and groups them by login, logins sorted
// and each login's items in Seq order. The Seq and Full that count are the
// sealed ones. An item that cannot be opened is left out; the login's next
// item then reads as a gap.
func (r bankFeedRun) openStreams(key bankfeed.InboxKeyPair, items []backendrpc.BankInboxItem) []bankStream {
	byLogin := map[string][]bankStreamItem{}
	for _, item := range items {
		p, err := bankfeed.OpenInbox(key.Private, r.sealOwner, r.workspace.Workspace, item.Encapsulated, item.Ciphertext)
		if err != nil {
			r.log.Warn("bank inbox item could not be opened", "item", item.ID, "err", err)
			continue
		}
		if p.EnrollmentID == "" || (item.EnrollmentID != "" && p.EnrollmentID != item.EnrollmentID) {
			r.log.Warn("bank inbox item names another login than its envelope", "item", item.ID)
			continue
		}
		byLogin[p.EnrollmentID] = append(byLogin[p.EnrollmentID], bankStreamItem{id: item.ID, payload: p})
	}
	out := make([]bankStream, 0, len(byLogin))
	for _, enrollmentID := range sortedKeys(byLogin) {
		s := byLogin[enrollmentID]
		sort.SliceStable(s, func(i, j int) bool { return s[i].payload.Seq < s[j].payload.Seq })
		out = append(out, bankStream{enrollmentID: enrollmentID, items: s})
	}
	return out
}

// applyStream applies one login's items in order from the household's
// recorded position. It returns the Seq of the last applied item that fed a
// linked account (0 for none) and the ids to acknowledge once the changes are
// on the server: those applied items and the items applied before.
//
// An item that fed no linked account is neither recorded nor acknowledged: an
// account linked later still needs its history. A failed apply stops the
// login; its remaining items wait for the next pass.
func (r bankFeedRun) applyStream(ctx context.Context, s bankStream, out *bankFeedOutcome) (int64, []int64, error) {
	pos, err := r.ledger.BankStreamPosition(s.enrollmentID)
	if err != nil {
		return 0, nil, fmt.Errorf("read how far bank login %s was applied: %w", s.enrollmentID, err)
	}
	entries := make([]bankfeed.StreamEntry, len(s.items))
	for i, it := range s.items {
		entries[i] = bankfeed.StreamEntry{Seq: it.payload.Seq, Full: it.payload.Full}
	}
	actions, _ := bankfeed.PlanStream(pos, entries)
	var reached int64
	var done []int64
	gapAsked := false
	for i, it := range s.items {
		switch actions[i] {
		case bankfeed.StreamSkip:
			done = append(done, it.id)
		case bankfeed.StreamGap:
			if !gapAsked {
				gapAsked = true
				r.log.Info("bank stream has a gap; asking for the whole history", "enrollment", s.enrollmentID,
					"seq", it.payload.Seq, "applied", pos.Seq, "known", pos.Known)
				r.requestFullHistory(ctx, s.enrollmentID)
			}
		case bankfeed.StreamApply:
			res, err := r.ledger.ApplyBankPayload(it.payload)
			if err != nil {
				return reached, done, fmt.Errorf("import bank item %d: %w", it.id, err)
			}
			out.Imports = append(out.Imports, res)
			if it.payload.Full && r.gaps != nil {
				r.gaps.resolved(s.enrollmentID)
			}
			if len(res.Accounts) > 0 {
				done = append(done, it.id)
				reached = it.payload.Seq
			}
		}
	}
	return reached, done, nil
}

// requestFullHistory asks the server for a login's whole history after a gap,
// unless that was asked recently. A refused request is asked again next pass.
func (r bankFeedRun) requestFullHistory(ctx context.Context, enrollmentID string) {
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	if r.gaps != nil && !r.gaps.due(enrollmentID, now) {
		return
	}
	_, err := r.server.RefreshNow(ctx, backendrpc.RefreshBankNowRequest{BankWorkspace: r.workspace, EnrollmentID: enrollmentID, FullHistory: true})
	switch {
	case err == nil, rpcprotocol.IsCode(err, "NotFound"):
		if r.gaps != nil {
			r.gaps.requested(enrollmentID, now)
		}
	default:
		r.log.Warn("bank history refetch after a gap failed; will retry", "enrollment", enrollmentID, "err", err)
	}
}

// sortedKeys returns a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// requestBackfills asks the server for the whole history of every login
// waiting for it. A login the server no longer knows is forgotten; any other
// failure is retried on the next pass.
func (r bankFeedRun) requestBackfills(ctx context.Context) {
	if r.backfills == nil {
		return
	}
	for _, enrollmentID := range r.backfills.list() {
		_, err := r.server.RefreshNow(ctx, backendrpc.RefreshBankNowRequest{BankWorkspace: r.workspace, EnrollmentID: enrollmentID, FullHistory: true})
		switch {
		case err == nil:
			r.backfills.done(enrollmentID)
			r.log.Info("bank history fetched again", "enrollment", enrollmentID)
		case rpcprotocol.IsCode(err, "NotFound"):
			r.backfills.done(enrollmentID)
		default:
			r.log.Warn("bank history refetch failed; will retry", "enrollment", enrollmentID, "err", err)
		}
	}
}
