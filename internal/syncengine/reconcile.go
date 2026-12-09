// SPDX-License-Identifier: MIT

package syncengine

import (
	"bytes"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/datasetguard"
	"github.com/monstercameron/CashFlux/internal/store"
)

// CheckDestructiveGuard runs the client-side destructive-write guard on
// decrypted plaintext snapshots. Running this on the client closes the gap
// where server-side inspection cannot read SEC6 ciphertext envelopes.
func CheckDestructiveGuard(prevJSON, nextJSON []byte, force bool) error {
	if force || len(bytes.TrimSpace(prevJSON)) == 0 || len(bytes.TrimSpace(nextJSON)) == 0 {
		return nil
	}
	prevCounts, okPrev := datasetguard.Inspect(prevJSON)
	nextCounts, okNext := datasetguard.Inspect(nextJSON)
	if !okPrev || !okNext {
		return nil
	}
	verdict := datasetguard.Check(prevCounts, nextCounts, datasetguard.DefaultPolicy)
	if verdict.Destructive {
		return fmt.Errorf("syncengine: %s", verdict.Reason)
	}
	return nil
}

func loadJSONIntoStore(db *store.SQLiteStore, raw []byte) error {
	ds, err := store.Import(raw)
	if err != nil {
		return err
	}
	return db.Load(ds)
}

func exportJSONFromStore(db *store.SQLiteStore) ([]byte, error) {
	ds, err := db.Snapshot()
	if err != nil {
		return nil, err
	}
	return store.Export(ds)
}
