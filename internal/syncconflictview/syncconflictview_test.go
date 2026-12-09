// SPDX-License-Identifier: MIT

package syncconflictview

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/i18n"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

var bundle = i18n.DefaultBundle()

func en(key string, args ...any) string { return bundle.T(i18n.English, key, args...) }

var names = map[string]string{
	"accounts/a1":   "Everyday checking",
	"categories/c1": "Groceries",
	"categories/c2": "Dining out",
	"members/m1":    "Erick",
}

func lookup(table, id string) (string, bool) {
	n, ok := names[table+"/"+id]
	return n, ok
}

func opts() Options {
	return Options{T: en, Lookup: lookup, Location: time.UTC, Now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func txn(desc string, cents int64, cat string) domain.Transaction {
	return domain.Transaction{
		ID: "t1", AccountID: "a1", Desc: desc, CategoryID: cat,
		Date:   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Amount: money.Money{Amount: cents, Currency: "USD"},
	}
}

// editEditItem is a transaction changed on both sides: amount and category
// differ on both (conflicting), the description changed only incoming.
func editEditItem(t *testing.T) syncconflict.Item {
	base := txn("Market", -1000, "c1")
	ours := txn("Market", -1250, "c2")
	theirs := txn("Market run", -1300, "c1")
	merged := txn("Market run", -1250, "c2")
	return syncconflict.Item{
		Table: "transactions", ID: "t1", DisplayName: "Market", Kind: syncconflict.KindEditEdit,
		Base: mustJSON(t, base), Ours: mustJSON(t, ours), Theirs: mustJSON(t, theirs), AutoMerged: mustJSON(t, merged),
		ConflictingFields: []string{"amount", "categoryId"},
		OursChangedAt:     time.Date(2026, 12, 9, 9, 5, 0, 0, time.UTC),
		TheirsChangedAt:   time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC),
		TheirsDevice:      "Erick's iPhone",
	}
}

func TestKindSummaries(t *testing.T) {
	for _, tc := range []struct {
		kind syncconflict.Kind
		want string
	}{
		{syncconflict.KindEditEdit, "Changed on this device and on Erick's iPhone"},
		{syncconflict.KindDeleteEdit, "You deleted it on this device; it was changed on Erick's iPhone"},
		{syncconflict.KindEditDelete, "You changed it on this device; it was deleted on Erick's iPhone"},
		{syncconflict.KindCreateCreate, "Added on this device and on Erick's iPhone with different details"},
		{"mystery", "Changed on this device and on Erick's iPhone"},
	} {
		if got := KindSummary(tc.kind, "Erick's iPhone", en); got != tc.want {
			t.Errorf("KindSummary(%s) = %q, want %q", tc.kind, got, tc.want)
		}
	}
}

func TestSource(t *testing.T) {
	for _, tc := range []struct{ device, author, want string }{
		{"Erick's iPhone", "", "Erick's iPhone"},
		{"", "Ana", "Ana"},
		{"iPad", "Ana", "Ana on iPad"},
		{"  ", "", "another device"},
	} {
		if got := Source(syncconflict.Item{TheirsDevice: tc.device, TheirsAuthor: tc.author}, en); got != tc.want {
			t.Errorf("Source(%q,%q) = %q, want %q", tc.device, tc.author, got, tc.want)
		}
	}
}

func TestTitleFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name string
		it   syncconflict.Item
		want string
	}{
		{"display name", syncconflict.Item{ID: "x", DisplayName: " Rent "}, "Rent"},
		{"name from ours", syncconflict.Item{ID: "x", Ours: json.RawMessage(`{"name":"Savings"}`)}, "Savings"},
		{"payee from theirs when ours deleted", syncconflict.Item{ID: "x", Theirs: json.RawMessage(`{"payee":"Shop"}`)}, "Shop"},
		{"id fallback", syncconflict.Item{ID: "x9"}, "Item x9"},
	} {
		if got := Title(tc.it, en); got != tc.want {
			t.Errorf("%s: Title = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTableTitleAndFieldLabel(t *testing.T) {
	if got := TableTitle("accounts", en); got != "Accounts" {
		t.Errorf("accounts = %q", got)
	}
	if got := TableTitle("debt_payee_rules", en); got != "Debt payee rules" {
		t.Errorf("fallback table = %q", got)
	}
	for field, want := range map[string]string{
		"categoryId":      "Category",
		"interestRateApr": "Interest rate",
		"liquidityScore":  "Liquidity score",
		"budgetIds":       "Budget",
		"due_day":         "Due day",
	} {
		if got := FieldLabel(field, en); got != want {
			t.Errorf("FieldLabel(%q) = %q, want %q", field, got, want)
		}
	}
}

func TestRowTestIDSanitizes(t *testing.T) {
	if got := RowTestID("accounts", "acc-1_x"); got != "sync-conflict-row-accounts-acc-1_x" {
		t.Errorf("plain id = %q", got)
	}
	if got := RowTestID("debt_payment_link_txns", `["l1","t2"]`); got != "sync-conflict-row-debt_payment_link_txns-_l1_t2_" {
		t.Errorf("composite id = %q", got)
	}
}

func TestWhen(t *testing.T) {
	o := opts()
	if got := When(time.Time{}, o); got != "unknown time" {
		t.Errorf("zero = %q", got)
	}
	if got := When(time.Date(2026, 12, 9, 15, 4, 0, 0, time.UTC), o); got != "Dec 9, 3:04 pm" {
		t.Errorf("same year = %q", got)
	}
	if got := When(time.Date(2025, 1, 2, 9, 0, 0, 0, time.UTC), o); got != "Jan 2, 2025, 9:00 am" {
		t.Errorf("other year = %q", got)
	}
}

func TestFormatValue(t *testing.T) {
	o := opts()
	for _, tc := range []struct {
		field string
		raw   string
		want  string
	}{
		{"amount", `{"Amount":-123456,"Currency":"USD"}`, "-$1,234.56"},
		{"amount", `{"Amount":500,"Currency":"JPY"}`, "¥500"},
		{"date", `"2026-12-01T00:00:00Z"`, "Dec 1, 2026"},
		{"clearedAt", `"2026-12-01T15:30:00Z"`, "Dec 1, 2026, 3:30 pm"},
		{"lockUntil", `"0001-01-01T00:00:00Z"`, "Not set"},
		{"cleared", `true`, "Yes"},
		{"cleared", `false`, "No"},
		{"categoryId", `"c1"`, "Groceries"},
		{"categoryId", `"gone"`, "gone"},
		{"memberIds", `["m1","m9"]`, "Erick, m9"},
		{"tags", `["food","weekly"]`, "food, weekly"},
		{"note", `""`, "Not set"},
		{"note", `null`, "Not set"},
		{"dueDayOfMonth", `15`, "15"},
		{"dueDayOfMonth", `0`, "0"},
		{"custom", `{"k":1}`, `{"k":1}`},
	} {
		v := decodeValue(t, tc.raw)
		if got := FormatValue(tc.field, v, o); got != tc.want {
			t.Errorf("FormatValue(%s, %s) = %q, want %q", tc.field, tc.raw, got, tc.want)
		}
	}
	long := decodeValue(t, `{"text":"`+strings.Repeat("x", 200)+`"}`)
	if got := []rune(FormatValue("custom", long, o)); len(got) != maxCompactLen || got[len(got)-1] != '…' {
		t.Errorf("long value not truncated: %d runes", len(got))
	}
}

func decodeValue(t *testing.T, raw string) any {
	t.Helper()
	obj, ok := decodeObject([]byte(`{"v":` + raw + `}`))
	if !ok {
		t.Fatalf("bad raw %s", raw)
	}
	return obj["v"]
}

func TestBuildDetailEditEdit(t *testing.T) {
	d := BuildDetail(editEditItem(t), opts())
	if !d.CanChooseFields || d.CanKeepBoth || !d.OursExists || !d.TheirsExists {
		t.Fatalf("flags = choose:%v both:%v ours:%v theirs:%v", d.CanChooseFields, d.CanKeepBoth, d.OursExists, d.TheirsExists)
	}
	if d.IncomingLabel != "Incoming (Erick's iPhone)" {
		t.Errorf("IncomingLabel = %q", d.IncomingLabel)
	}
	got := map[string]Field{}
	var order []string
	for _, f := range d.Fields {
		got[f.Key] = f
		order = append(order, f.Key)
	}
	if want := []string{"amount", "categoryId", "desc"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("field order = %v, want %v (conflicting first, then by label)", order, want)
	}
	if f := got["amount"]; !f.Conflicting || f.Ours != "-$12.50" || f.Theirs != "-$13.00" || f.Label != "Amount" {
		t.Errorf("amount = %+v", f)
	}
	if f := got["categoryId"]; !f.Conflicting || f.Ours != "Dining out" || f.Theirs != "Groceries" {
		t.Errorf("category = %+v", f)
	}
	if f := got["desc"]; f.Conflicting || f.Merged != "Market run" {
		t.Errorf("desc = %+v", f)
	}
	// accountId, date are equal; zero-valued fields omitted by omitempty are not counted.
	if d.SameCount != 2 {
		t.Errorf("SameCount = %d, want 2", d.SameCount)
	}
	res := d.Result(map[string]syncconflict.Side{"amount": syncconflict.SideTheirs})
	want := []ResultField{
		{Key: "amount", Label: "Amount", Value: "-$13.00", Conflicting: true},
		{Key: "categoryId", Label: "Category", Pending: true, Conflicting: true},
		{Key: "desc", Label: "Description", Value: "Market run"},
	}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("Result = %+v\nwant %+v", res, want)
	}
}

func TestBuildDetailDeleteKinds(t *testing.T) {
	acct := domain.Account{ID: "a1", Name: "Savings", Currency: "USD", OpeningBalance: money.Money{Amount: 5000, Currency: "USD"}}
	for _, tc := range []struct {
		name         string
		kind         syncconflict.Kind
		ours, theirs json.RawMessage
		deletedSide  string
	}{
		{"delete-edit", syncconflict.KindDeleteEdit, nil, mustJSON(t, acct), "ours"},
		{"edit-delete", syncconflict.KindEditDelete, mustJSON(t, acct), nil, "theirs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := BuildDetail(syncconflict.Item{Table: "accounts", ID: "a1", Kind: tc.kind, Ours: tc.ours, Theirs: tc.theirs}, opts())
			if d.CanChooseFields || d.CanKeepBoth {
				t.Fatal("delete conflicts must offer only whole-record choices")
			}
			if d.SameCount != 0 || len(d.Fields) == 0 {
				t.Fatalf("fields = %d same = %d", len(d.Fields), d.SameCount)
			}
			for _, f := range d.Fields {
				deleted := f.Ours
				if tc.deletedSide == "theirs" {
					deleted = f.Theirs
				}
				if deleted != "Deleted" || f.Conflicting {
					t.Errorf("field %s = %+v", f.Key, f)
				}
				if f.Key == "openingBalance" && (f.Ours+f.Theirs) != "Deleted$50.00" && (f.Ours+f.Theirs) != "$50.00Deleted" {
					t.Errorf("openingBalance = %+v", f)
				}
			}
		})
	}
}

func TestBuildDetailCreateCreateAndRawRows(t *testing.T) {
	it := syncconflict.Item{
		Table: "categories", ID: "c7", Kind: syncconflict.KindCreateCreate,
		Ours:              json.RawMessage(`{"id":"c7","name":"Pets","kind":"expense"}`),
		Theirs:            json.RawMessage(`{"id":"c7","name":"Pet care","kind":"expense"}`),
		ConflictingFields: []string{"name"},
	}
	d := BuildDetail(it, opts())
	if !d.CanKeepBoth || !d.CanChooseFields || d.SameCount != 1 || len(d.Fields) != 1 || d.Fields[0].Key != "name" {
		t.Fatalf("detail = %+v", d)
	}
}

func TestGroupsOrderAndRows(t *testing.T) {
	items := []syncconflict.Item{
		{Table: "zebra_things", ID: "z", DisplayName: "Z"},
		{Table: "transactions", ID: "t2", DisplayName: "beta"},
		{Table: "accounts", ID: "a1", DisplayName: "Checking", Kind: syncconflict.KindEditDelete, TheirsAuthor: "Ana"},
		{Table: "transactions", ID: "t1", DisplayName: "Alpha"},
		{Table: "audit_log", ID: "l", DisplayName: "L"},
	}
	gs := Groups(items, opts())
	var tables []string
	for _, g := range gs {
		tables = append(tables, g.Table)
	}
	if want := []string{"accounts", "transactions", "audit_log", "zebra_things"}; !reflect.DeepEqual(tables, want) {
		t.Fatalf("group order = %v, want %v", tables, want)
	}
	if gs[1].Rows[0].ID != "t1" || gs[1].Rows[1].ID != "t2" {
		t.Errorf("rows not sorted by title: %+v", gs[1].Rows)
	}
	r := gs[0].Rows[0]
	if r.Summary != "You changed it on this device; it was deleted on Ana" || r.TestID != "sync-conflict-row-accounts-a1" || r.Key != "accounts/a1" {
		t.Errorf("row = %+v", r)
	}
}

func TestDecideAndValidate(t *testing.T) {
	ee := editEditItem(t)
	cc := syncconflict.Item{Table: "categories", ID: "c7", Kind: syncconflict.KindCreateCreate,
		Ours: json.RawMessage(`{"name":"A"}`), Theirs: json.RawMessage(`{"name":"B"}`), ConflictingFields: []string{"name"}}
	de := syncconflict.Item{Table: "accounts", ID: "a1", Kind: syncconflict.KindDeleteEdit, Theirs: json.RawMessage(`{"name":"A"}`)}
	both := map[string]syncconflict.Side{"amount": syncconflict.SideOurs, "categoryId": syncconflict.SideTheirs}

	for _, tc := range []struct {
		name string
		it   syncconflict.Item
		res  syncconflict.Resolution
		want error
	}{
		{"ours", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceOurs}, nil},
		{"theirs on delete-edit", de, syncconflict.Resolution{Table: "accounts", ID: "a1", Choice: syncconflict.ChoiceTheirs}, nil},
		{"both on create-create", cc, syncconflict.Resolution{Table: "categories", ID: "c7", Choice: syncconflict.ChoiceBoth}, nil},
		{"both on edit-edit", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceBoth}, ErrKeepBothNotAllowed},
		{"fields complete", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceFields, Fields: both}, nil},
		{"fields missing one", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceFields,
			Fields: map[string]syncconflict.Side{"amount": syncconflict.SideOurs}}, ErrMissingField},
		{"fields extra", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceFields,
			Fields: map[string]syncconflict.Side{"amount": "ours", "categoryId": "ours", "desc": "ours"}}, ErrUnknownField},
		{"fields bad side", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceFields,
			Fields: map[string]syncconflict.Side{"amount": "ours", "categoryId": "mine"}}, ErrBadSide},
		{"fields on delete-edit", de, syncconflict.Resolution{Table: "accounts", ID: "a1", Choice: syncconflict.ChoiceFields}, ErrFieldsNotAllowed},
		{"ours with fields", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceOurs, Fields: both}, ErrUnknownField},
		{"wrong record", ee, syncconflict.Resolution{Table: "transactions", ID: "t9", Choice: syncconflict.ChoiceOurs}, ErrUnknownRecord},
		{"unknown choice", ee, syncconflict.Resolution{Table: "transactions", ID: "t1", Choice: "maybe"}, ErrUnknownChoice},
	} {
		if err := Validate(tc.it, tc.res); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: Validate = %v, want %v", tc.name, err, tc.want)
		}
	}

	r, err := DecideFields(ee, both)
	if err != nil || r.Choice != syncconflict.ChoiceFields || !reflect.DeepEqual(r.Fields, both) {
		t.Fatalf("DecideFields = %+v, %v", r, err)
	}
	both["amount"] = syncconflict.SideTheirs // the resolution owns a copy
	if r.Fields["amount"] != syncconflict.SideOurs {
		t.Error("DecideFields shares the caller's map")
	}
	stale := map[string]syncconflict.Side{"amount": "ours", "categoryId": "theirs", "desc": "ours"}
	if _, err := DecideFields(ee, CurrentPicks(ee, stale)); err != nil {
		t.Errorf("DecideFields with pruned stale picks = %v", err)
	}
	if got := MissingPicks(ee, map[string]syncconflict.Side{"categoryId": "ours"}); !reflect.DeepEqual(got, []string{"amount"}) {
		t.Errorf("MissingPicks = %v", got)
	}
	if _, err := Decide(ee, syncconflict.ChoiceBoth); !errors.Is(err, ErrKeepBothNotAllowed) {
		t.Errorf("Decide both = %v", err)
	}
}

func TestBulkAndValidateAll(t *testing.T) {
	items := []syncconflict.Item{editEditItem(t), {Table: "accounts", ID: "a1", Kind: syncconflict.KindDeleteEdit}}
	rs, err := Bulk(items, syncconflict.ChoiceTheirs)
	if err != nil || len(rs) != 2 || rs[0].Choice != syncconflict.ChoiceTheirs || rs[1].ID != "a1" {
		t.Fatalf("Bulk = %+v, %v", rs, err)
	}
	if _, err := Bulk(items, syncconflict.ChoiceBoth); !errors.Is(err, ErrUnknownChoice) {
		t.Errorf("Bulk both = %v", err)
	}
	dup := append(rs, rs[0])
	if err := ValidateAll(items, dup); !errors.Is(err, ErrDuplicate) {
		t.Errorf("duplicate = %v", err)
	}
	if err := ValidateAll(items[:1], rs); !errors.Is(err, ErrUnknownRecord) {
		t.Errorf("unknown = %v", err)
	}
}

func TestErrorMessage(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{ErrMissingField, "Choose a value for every highlighted detail first."},
		{ErrUnknownRecord, "This item was already sorted out. The list has been refreshed."},
		{ErrBadSide, "That choice doesn't fit this item. Please pick again."},
		{errors.New("engine: disk full"), "We couldn't save your decision. Nothing was changed. Please try again."},
	} {
		if got := ErrorMessage(tc.err, en); got != tc.want {
			t.Errorf("ErrorMessage(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
