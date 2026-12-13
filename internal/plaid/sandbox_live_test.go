// SPDX-License-Identifier: MIT

//go:build plaidsandbox

package plaid

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// TestPlaidSandboxLive checks the assumptions docs/BANK_FEED_PLAID.md marks
// "to confirm in sandbox" against Plaid's real sandbox. It is opt-in:
//
//	set -a; . ~/.config/cashflux/plaid-sandbox.env; set +a
//	go test -tags plaidsandbox -run PlaidSandboxLive -v ./internal/plaid
//
// It only ever talks to sandbox.plaid.com, uses Plaid's fake test bank, and
// removes the Item it creates.
func TestPlaidSandboxLive(t *testing.T) {
	id, secret := os.Getenv("CASHFLUX_SERVER_PLAID_CLIENT_ID"), os.Getenv("CASHFLUX_SERVER_PLAID_SECRET")
	if id == "" || secret == "" {
		t.Skip("set CASHFLUX_SERVER_PLAID_CLIENT_ID and CASHFLUX_SERVER_PLAID_SECRET (sandbox)")
	}
	c, err := New(Config{BaseURL: BaseURL("sandbox"), ClientID: id, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	if _, err := c.CreateLinkToken(ctx, LinkTokenRequest{ClientName: "CashFlux", ClientUserID: "sandbox-check", DaysRequested: 730}); err != nil {
		t.Fatalf("link token: %v", err)
	}
	t.Log("link token: created")

	var created struct {
		PublicToken string `json:"public_token"`
	}
	if err := c.call(ctx, "/sandbox/public_token/create", map[string]any{
		"institution_id":   "ins_109508",
		"initial_products": []string{"transactions"},
		"options":          map[string]any{"transactions": map[string]any{"days_requested": 730}},
	}, &created); err != nil {
		t.Fatalf("sandbox public token: %v", err)
	}
	ex, err := c.ExchangePublicToken(ctx, created.PublicToken)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	t.Cleanup(func() {
		if err := c.RemoveItem(context.Background(), ex.AccessToken); err != nil {
			t.Logf("remove item: %v", err)
		}
	})
	if _, err := c.ExchangePublicToken(ctx, created.PublicToken); err != nil {
		t.Logf("second exchange of the same public token: refused (%s)", Code(err))
	} else {
		t.Log("second exchange of the same public token: accepted")
	}

	var res SyncResult
	for i := 0; i < 20; i++ {
		res, err = c.Sync(ctx, ex.AccessToken, "")
		if err != nil {
			t.Fatalf("sync: %v", err)
		}
		if res.UpdateStatus == bankfeed.PlaidUpdateHistoricalComplete && len(res.Added) > 0 {
			break
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("sync: status=%s added=%d modified=%d removed=%d accounts=%d cursor=%t",
		res.UpdateStatus, len(res.Added), len(res.Modified), len(res.Removed), len(res.Accounts), res.NextCursor != "")

	accounts, err := c.Accounts(ctx, ex.AccessToken)
	if err != nil {
		t.Fatalf("accounts: %v", err)
	}
	byID := map[string]bankfeed.BankAccountSnapshot{}
	for _, a := range accounts.Accounts {
		byID[a.AccountID] = a
		cur := "nil"
		if a.Balances.Current != nil {
			cur = a.Balances.Current.String()
		}
		t.Logf("account %s/%s current=%s", a.Type, a.Subtype, cur)
	}
	for _, a := range res.Accounts {
		t.Logf("sync carried balance for %s/%s: %t", a.Type, a.Subtype, a.Balances.Current != nil)
	}

	type tally struct{ pos, neg, pending, linked int }
	per := map[string]*tally{}
	samples := map[string][]string{}
	for _, tx := range res.Added {
		a := byID[tx.AccountID]
		key := a.Type + "/" + a.Subtype
		if per[key] == nil {
			per[key] = &tally{}
		}
		if strings.HasPrefix(tx.Amount.String(), "-") {
			per[key].neg++
		} else {
			per[key].pos++
		}
		if tx.Pending {
			per[key].pending++
		}
		if tx.PendingTransactionID != "" {
			per[key].linked++
		}
		if len(samples[key]) < 6 {
			samples[key] = append(samples[key], tx.Amount.String()+" "+tx.Name)
		}
	}
	keys := make([]string, 0, len(per))
	for k := range per {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := per[k]
		t.Logf("%s: positive=%d negative=%d pending=%d posted-from-pending=%d; e.g. %s",
			k, p.pos, p.neg, p.pending, p.linked, strings.Join(samples[k], " | "))
	}

	again, err := c.Sync(ctx, ex.AccessToken, res.NextCursor)
	if err != nil {
		t.Fatalf("incremental sync: %v", err)
	}
	t.Logf("incremental sync from the stored cursor: added=%d modified=%d removed=%d", len(again.Added), len(again.Modified), len(again.Removed))
}
