// SPDX-License-Identifier: MIT

package bankfeed

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeSyncPageKeepsNullBalancesMissing(t *testing.T) {
	body := []byte(`{
  "added": [{"transaction_id": "t1", "account_id": "a1", "amount": 12.5, "iso_currency_code": null,
    "unofficial_currency_code": "usdc", "date": "2026-12-10", "authorized_date": null, "name": "SHELL 123",
    "merchant_name": null, "pending": true, "pending_transaction_id": null,
    "personal_finance_category": {"primary": "TRANSPORTATION", "detailed": "TRANSPORTATION_GAS"}}],
  "modified": [], "removed": [{"transaction_id": "t0", "account_id": "a1"}],
  "next_cursor": "c1", "has_more": false, "transactions_update_status": "INITIAL_UPDATE_COMPLETE",
  "accounts": [{"account_id": "a1", "name": "Card", "official_name": null, "mask": "0005", "type": "credit", "subtype": "credit card",
    "balances": {"current": 410.1, "available": null, "limit": 2000, "iso_currency_code": "USD", "unofficial_currency_code": null}}]
}`)
	p, err := DecodeSyncPage(body)
	if err != nil {
		t.Fatal(err)
	}
	tx := p.Added[0]
	if tx.Amount.String() != "12.5" || tx.Currency() != "USDC" || tx.MerchantName != "" || !tx.Pending || tx.CategoryHint() != "TRANSPORTATION" {
		t.Fatalf("transaction = %+v", tx)
	}
	if d, err := tx.Day(); err != nil || d.Format("2006-01-02") != "2026-12-10" {
		t.Fatalf("Day = %v, %v", d, err)
	}
	a := p.Accounts[0]
	if !a.IsCredit() || !a.IsDebt() || a.Currency() != "USD" || a.Balances.Available != nil || a.Balances.Current.String() != "410.1" {
		t.Fatalf("account = %+v", a)
	}
	if p.Removed[0].TransactionID != "t0" || p.NextCursor != "c1" || p.TransactionsUpdateStatus != PlaidUpdateInitialComplete {
		t.Fatalf("page = %+v", p)
	}

	// Sealing re-encodes the snapshot: a missing balance must stay missing,
	// never become a zero.
	out, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "available") {
		t.Fatalf("re-encoded account invents an available balance: %s", out)
	}
	if _, err := DecodeSyncPage([]byte(`{"added": 5}`)); err == nil {
		t.Fatal("a malformed page decoded")
	}
}

func TestDecodeAccountsResponse(t *testing.T) {
	r, err := DecodeAccountsResponse([]byte(`{"accounts":[{"account_id":"a1","type":"loan","balances":{"current":100}}],"item":{"item_id":"i1","institution_id":"ins_1"}}`))
	if err != nil || r.Item.ItemID != "i1" || !r.Accounts[0].IsDebt() || r.Accounts[0].IsCredit() || r.Accounts[0].Currency() != "" {
		t.Fatalf("accounts = %+v, %v", r, err)
	}
}
