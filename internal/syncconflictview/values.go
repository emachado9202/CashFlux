// SPDX-License-Identifier: MIT

package syncconflictview

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/money"
)

// maxCompactLen caps the compact text shown for a value this package does not
// know how to present.
const maxCompactLen = 80

// refTables maps a field that holds a record ID (or a list of IDs) to the table
// the ID belongs to, so the value can be shown by name.
var refTables = map[string]string{
	"accountId":         "accounts",
	"transferAccountId": "accounts",
	"billAccountId":     "accounts",
	"accountIds":        "accounts",
	"categoryId":        "categories",
	"categoryIds":       "categories",
	"parentId":          "categories",
	"ownerId":           "members",
	"memberId":          "members",
	"memberIds":         "members",
	"goalId":            "goals",
	"linkedGoalId":      "goals",
	"budgetIds":         "budgets",
	"institutionId":     "institutions",
	"holdingId":         "holdings",
}

// decodeObject parses a JSON object row, keeping numbers exact. It reports
// false for an absent row or anything that is not an object.
func decodeObject(raw []byte) (map[string]any, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

// isUnset reports whether a field value carries no information: absent, null,
// an empty string, list or object, false, zero, or the zero time. Rows are
// encoded with omitempty, so such values and a missing field mean the same.
func isUnset(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		if x == "" {
			return true
		}
		if t, ok := parseTime(x); ok && t.IsZero() {
			return true
		}
		return false
	case bool:
		return !x
	case json.Number:
		f, err := x.Float64()
		return err == nil && f == 0
	case []any:
		return len(x) == 0
	case map[string]any:
		if len(x) == 0 {
			return true
		}
		if m, ok := asMoney(x); ok {
			return m.Amount == 0 && m.Currency == ""
		}
		return false
	default:
		return false
	}
}

// sameValue reports whether two field values are equal once unset values are
// treated alike.
func sameValue(a, b any) bool {
	if isUnset(a) && isUnset(b) {
		return true
	}
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

// parseTime parses an RFC 3339 timestamp as encoding/json writes time.Time.
func parseTime(s string) (time.Time, bool) {
	if len(s) < len("2006-01-02T15:04:05Z") || s[4] != '-' || s[10] != 'T' {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// asMoney recognizes a money.Money row value, encoded as {"Amount", "Currency"}.
func asMoney(obj map[string]any) (money.Money, bool) {
	if len(obj) != 2 {
		return money.Money{}, false
	}
	var amt json.Number
	var cur string
	var haveAmt, haveCur bool
	for k, v := range obj {
		switch strings.ToLower(k) {
		case "amount":
			amt, haveAmt = v.(json.Number)
		case "currency":
			cur, haveCur = v.(string)
		}
	}
	if !haveAmt || !haveCur {
		return money.Money{}, false
	}
	n, err := amt.Int64()
	if err != nil {
		return money.Money{}, false
	}
	return money.Money{Amount: n, Currency: cur}, true
}

// FormatValue renders one field value for a person to read: money with its
// currency, dates, yes or no, names instead of record IDs, and compact text
// for anything else.
func FormatValue(field string, v any, o Options) string {
	if isUnset(v) {
		switch x := v.(type) {
		case bool:
			return tr(o.T, "syncConflicts.valueNo")
		case json.Number:
			return x.String()
		}
		return tr(o.T, "syncConflicts.valueNotSet")
	}
	switch x := v.(type) {
	case string:
		if t, ok := parseTime(x); ok {
			return formatTime(t, o)
		}
		return resolveName(field, x, o)
	case bool:
		return tr(o.T, "syncConflicts.valueYes")
	case json.Number:
		return x.String()
	case map[string]any:
		if m, ok := asMoney(x); ok {
			return formatMoney(m)
		}
	case []any:
		if names, ok := stringList(field, x, o); ok {
			return names
		}
	}
	return compact(v)
}

// formatMoney shows an amount with its currency symbol, grouping and a leading
// minus sign for negatives ("-$1,234.56"), which reads more plainly than
// accounting parentheses for people comparing two values.
func formatMoney(m money.Money) string {
	s, err := money.FormatAccountingChecked(m.Amount, currency.Decimals(m.Currency), currency.Symbol(m.Currency))
	if err != nil {
		return m.String()
	}
	if m.Amount < 0 {
		s = "-" + strings.TrimSuffix(strings.TrimPrefix(s, "("), ")")
	}
	return s
}

// formatTime shows a date-only value (midnight UTC) as a calendar date, and any
// other moment in the caller's time zone.
func formatTime(t time.Time, o Options) string {
	u := t.UTC()
	if u.Hour() == 0 && u.Minute() == 0 && u.Second() == 0 && u.Nanosecond() == 0 {
		return u.Format("Jan 2, 2006")
	}
	loc := o.Location
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("Jan 2, 2006, 3:04 pm")
}

// resolveName shows a referenced record by name when the field is a known
// reference and the lookup knows the ID.
func resolveName(field, s string, o Options) string {
	table, ok := refTables[field]
	if !ok || o.Lookup == nil {
		return s
	}
	if name, ok := o.Lookup(table, s); ok && name != "" {
		return name
	}
	return s
}

// stringList joins a list of strings (resolving IDs to names) with commas.
func stringList(field string, xs []any, o Options) (string, bool) {
	parts := make([]string, 0, len(xs))
	for _, x := range xs {
		s, ok := x.(string)
		if !ok {
			return "", false
		}
		parts = append(parts, resolveName(field, s, o))
	}
	return strings.Join(parts, ", "), true
}

// compact renders a value as short single-line text.
func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	s := string(b)
	if r := []rune(s); len(r) > maxCompactLen {
		s = string(r[:maxCompactLen-1]) + "…"
	}
	return s
}

// FieldLabel names a field in plain English, using the catalog when it knows
// the field and a readable form of the field name otherwise.
func FieldLabel(field string, t Translate) string {
	if s, ok := lookupKey(t, "syncConflicts.field."+field); ok {
		return s
	}
	return humanize(field)
}

// humanize turns "interestRateApr" into "Interest rate apr" and drops a
// trailing "Id"/"Ids" ("categoryId" becomes "Category").
func humanize(field string) string {
	base := field
	for _, suffix := range []string{"Ids", "Id"} {
		if strings.HasSuffix(base, suffix) && len(base) > len(suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	var words []string
	var cur []rune
	for _, r := range base {
		if r == '_' || r == ' ' {
			if len(cur) > 0 {
				words = append(words, string(cur))
				cur = nil
			}
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			words = append(words, string(cur))
			cur = nil
		}
		cur = append(cur, unicode.ToLower(r))
	}
	if len(cur) > 0 {
		words = append(words, string(cur))
	}
	if len(words) == 0 {
		return field
	}
	return capitalize(strings.Join(words, " "))
}

// sortedKeys returns the union of the objects' keys, sorted, without "id".
func sortedKeys(objs ...map[string]any) []string {
	seen := map[string]bool{}
	for _, o := range objs {
		for k := range o {
			if k != "id" {
				seen[k] = true
			}
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
