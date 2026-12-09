// SPDX-License-Identifier: MIT

package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// RecordRow is one stored record in the same form change capture uses: the
// table, the record key, and the row value (KV values as JSON strings, the
// settings row without the on-device OpenAI key).
type RecordRow struct {
	Table string          `json:"table"`
	ID    string          `json:"id"`
	Value json.RawMessage `json:"value"`
}

// Records reads every synced record, sorted by table then key. Values are read
// with the same expressions as the capture triggers, so they compare byte for
// byte with captured before- and after-images.
func (s *SQLiteStore) Records() ([]RecordRow, error) {
	if err := s.ensureDebtPaymentSchema(); err != nil {
		return nil, err
	}
	existing, err := tableNames(s.db)
	if err != nil {
		return nil, err
	}
	var out []RecordRow
	for _, table := range recordTables() {
		if !existing[table.name] {
			continue
		}
		rows, err := s.db.Query("SELECT " + table.key + ", " + table.value + " FROM " + table.name)
		if err != nil {
			return nil, fmt.Errorf("store: read %s records: %w", table.name, err)
		}
		for rows.Next() {
			var id, value string
			if err := rows.Scan(&id, &value); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("store: decode %s record: %w", table.name, err)
			}
			raw := json.RawMessage(value)
			if table.name == "settings" {
				if raw, err = redactRecordSettings(raw); err != nil {
					_ = rows.Close()
					return nil, err
				}
			}
			out = append(out, RecordRow{Table: table.name, ID: id, Value: raw})
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, fmt.Errorf("store: read %s records: %w", table.name, err)
		}
	}
	SortRecords(out)
	return out, nil
}

// SortRecords orders rows by table, then key.
func SortRecords(rows []RecordRow) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Table != rows[j].Table {
			return rows[i].Table < rows[j].Table
		}
		return rows[i].ID < rows[j].ID
	})
}

// DatasetRecords reads the records of a dataset export (as produced by Export)
// by loading it into a scratch in-memory store.
func DatasetRecords(dataset []byte) ([]RecordRow, error) {
	ds, err := Import(dataset)
	if err != nil {
		return nil, err
	}
	db, err := NewMemory()
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	if err := db.Load(ds); err != nil {
		return nil, fmt.Errorf("store: load dataset for records: %w", err)
	}
	return db.Records()
}

// RecordsDataset builds a dataset export holding exactly rows, the inverse of
// DatasetRecords.
func RecordsDataset(rows []RecordRow) ([]byte, error) {
	db, err := NewMemory()
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	changes := make([]RecordChange, 0, len(rows))
	for _, r := range rows {
		changes = append(changes, RecordChange{Table: r.Table, ID: r.ID, After: r.Value})
	}
	if err := db.ReplayChanges(changes); err != nil {
		return nil, fmt.Errorf("store: build dataset from records: %w", err)
	}
	ds, err := db.Snapshot()
	if err != nil {
		return nil, err
	}
	return Export(ds)
}

// DiffRecords returns the changes that turn before into after, one per record
// that differs, in table-then-key order. Values are compared as JSON (key order
// and whitespace ignored) so a re-encoded but equal row is not a change.
func DiffRecords(before, after []RecordRow) []RecordChange {
	type key struct{ table, id string }
	old := make(map[key]json.RawMessage, len(before))
	for _, r := range before {
		old[key{r.Table, r.ID}] = r.Value
	}
	var out []RecordChange
	seen := make(map[key]bool, len(after))
	for _, r := range after {
		k := key{r.Table, r.ID}
		seen[k] = true
		prev, ok := old[k]
		if ok && sameJSON(prev, r.Value) {
			continue
		}
		c := RecordChange{Table: r.Table, ID: r.ID, After: r.Value}
		if ok {
			c.Before = prev
		}
		out = append(out, c)
	}
	for _, r := range before {
		if !seen[key{r.Table, r.ID}] {
			out = append(out, RecordChange{Table: r.Table, ID: r.ID, Before: r.Value})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Table != out[j].Table {
			return out[i].Table < out[j].Table
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	ca, errA := canonicalJSON(a)
	cb, errB := canonicalJSON(b)
	return errA == nil && errB == nil && bytes.Equal(ca, cb)
}

// canonicalJSON re-encodes a value with sorted keys, keeping numbers as written.
func canonicalJSON(raw json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}
