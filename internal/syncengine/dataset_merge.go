// SPDX-License-Identifier: MIT

package syncengine

import (
	"fmt"
	"strings"

	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/store"
)

// DatasetToCheckpointSnapshot projects a decrypted store.Dataset JSON onto a
// deterministic conflictcheckpoint.Snapshot and entity counts so the conflict
// UI can display exact human-readable diffs between local and server copies.
func DatasetToCheckpointSnapshot(rawJSON []byte) (conflictcheckpoint.Snapshot, map[string]int, error) {
	if len(rawJSON) == 0 {
		return conflictcheckpoint.Snapshot{Available: false}, nil, nil
	}
	ds, err := store.Import(rawJSON)
	if err != nil {
		return conflictcheckpoint.Snapshot{Available: false}, nil, fmt.Errorf("syncengine: decode dataset for checkpoint: %w", err)
	}
	counts := map[string]int{
		"accounts":     len(ds.Accounts),
		"categories":   len(ds.Categories),
		"transactions": len(ds.Transactions),
		"budgets":      len(ds.Budgets),
		"goals":        len(ds.Goals),
		"tasks":        len(ds.Tasks),
		"recurring":    len(ds.Recurring),
		"artifacts":    len(ds.Artifacts),
	}
	var records []conflictcheckpoint.Record
	for _, a := range ds.Accounts {
		records = append(records, conflictcheckpoint.Record{
			Entity: "account",
			ID:     a.ID,
			Label:  strings.TrimSpace(a.Name),
			Values: map[string]string{
				"name":                   a.Name,
				"class":                  string(a.Class),
				"type":                   string(a.Type),
				"currency":               a.Currency,
				"archived":               fmt.Sprintf("%t", a.Archived),
				"opening_balance":        fmt.Sprintf("%d:%s", a.OpeningBalance.Amount, a.OpeningBalance.Currency),
				"liability_sign":         string(a.LiabilitySign),
				"exclude_from_net_worth": fmt.Sprintf("%t", a.ExcludeFromNetWorth),
				"notes":                  a.Notes,
			},
		})
	}
	for _, c := range ds.Categories {
		records = append(records, conflictcheckpoint.Record{
			Entity: "category",
			ID:     c.ID,
			Label:  strings.TrimSpace(c.Name),
			Values: map[string]string{
				"name":   c.Name,
				"parent": c.ParentID,
				"kind":   string(c.Kind),
			},
		})
	}
	for _, tx := range ds.Transactions {
		label := strings.TrimSpace(tx.Payee)
		if label == "" {
			label = strings.TrimSpace(tx.Desc)
		}
		if label == "" {
			label = tx.ID
		}
		records = append(records, conflictcheckpoint.Record{
			Entity: "transaction",
			ID:     tx.ID,
			Label:  fmt.Sprintf("%s (%s, %d %s)", label, tx.Date.Format("2006-01-02"), tx.Amount.Amount, tx.Amount.Currency),
			Values: map[string]string{
				"date":                 tx.Date.Format("2006-01-02"),
				"amount":               fmt.Sprintf("%d", tx.Amount.Amount),
				"currency":             tx.Amount.Currency,
				"payee":                tx.Payee,
				"desc":                 tx.Desc,
				"account":              tx.AccountID,
				"category":             tx.CategoryID,
				"cleared":              fmt.Sprintf("%t", tx.Cleared),
				"transfer_account":     tx.TransferAccountID,
				"transfer_group":       tx.TransferGroupID,
				"exclude_from_reports": fmt.Sprintf("%t", tx.ExcludeFromReports),
				"reviewed":             fmt.Sprintf("%t", tx.Reviewed),
			},
		})
	}
	for _, b := range ds.Budgets {
		records = append(records, conflictcheckpoint.Record{
			Entity: "budget",
			ID:     b.ID,
			Label:  fmt.Sprintf("%s (%d %s)", b.Name, b.Limit.Amount, b.Limit.Currency),
			Values: map[string]string{
				"name":     b.Name,
				"category": b.CategoryID,
				"limit":    fmt.Sprintf("%d", b.Limit.Amount),
				"currency": b.Limit.Currency,
				"period":   string(b.Period),
				"rollover": fmt.Sprintf("%t", b.Rollover),
				"owner":    b.OwnerID,
			},
		})
	}
	for _, g := range ds.Goals {
		records = append(records, conflictcheckpoint.Record{
			Entity: "goal",
			ID:     g.ID,
			Label:  strings.TrimSpace(g.Name),
			Values: map[string]string{
				"name":    g.Name,
				"target":  fmt.Sprintf("%d", g.TargetAmount.Amount),
				"current": fmt.Sprintf("%d", g.CurrentAmount.Amount),
			},
		})
	}
	for _, tk := range ds.Tasks {
		records = append(records, conflictcheckpoint.Record{
			Entity: "task",
			ID:     tk.ID,
			Label:  strings.TrimSpace(tk.Title),
			Values: map[string]string{
				"title":  tk.Title,
				"status": string(tk.Status),
			},
		})
	}
	return conflictcheckpoint.Snapshot{Available: true, Records: records}, counts, nil
}

// CompareDatasetSnapshots compares local and server dataset JSON snapshots,
// distinguishing revision-only equivalent copies from differences in fields
// outside the summarized record list.
func CompareDatasetSnapshots(localJSON, serverJSON []byte) (conflictcheckpoint.Comparison, error) {
	localSnap, _, err := DatasetToCheckpointSnapshot(localJSON)
	if err != nil {
		return conflictcheckpoint.Comparison{}, err
	}
	serverSnap, _, err := DatasetToCheckpointSnapshot(serverJSON)
	if err != nil {
		return conflictcheckpoint.Comparison{}, err
	}
	cmp, err := conflictcheckpoint.Compare(localSnap, serverSnap)
	if err != nil || !cmp.Available {
		return cmp, err
	}
	if len(cmp.Changes) == 0 {
		localDS, errL := store.Import(localJSON)
		serverDS, errS := store.Import(serverJSON)
		if errL == nil && errS == nil {
			canonL, e1 := store.Export(localDS)
			canonS, e2 := store.Export(serverDS)
			if e1 == nil && e2 == nil {
				if string(canonL) == string(canonS) {
					cmp.SnapshotsEquivalent = true
				} else {
					cmp.HasUnshownDifferences = true
				}
			}
		}
	}
	return cmp, nil
}
