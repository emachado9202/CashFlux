// SPDX-License-Identifier: MIT

package appstate

import (
	"errors"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// normalizeRecurringTransfer checks a recurring transfer against the
// household's accounts and returns it in its stored shape: a negative amount
// (money leaving the source account) and no category, because a transfer
// between the household's own accounts is neither spending nor income.
//
// The accounts are checked only when the save chooses them, that is when they
// differ from the saved item (prior). Saves that leave them alone, such as
// pausing, a price change or a category merge, must keep working after one of
// the accounts is archived; posting refuses such a transfer on its own.
func normalizeRecurringTransfer(r domain.Recurring, accounts []domain.Account, prior domain.Recurring) (domain.Recurring, error) {
	if r.AccountID == "" {
		return r, errors.New("choose the account the money comes from")
	}
	if r.AccountID == r.TransferAccountID {
		return r, errors.New("choose two different accounts for a transfer")
	}
	unchanged := prior.ID != "" && prior.AccountID == r.AccountID && prior.TransferAccountID == r.TransferAccountID
	for _, id := range []string{r.AccountID, r.TransferAccountID} {
		if unchanged {
			break
		}
		account, ok := domain.AccountByID(accounts, id)
		if !ok {
			return r, errors.New("choose an existing account")
		}
		if account.Archived {
			return r, errors.New("choose an account that is not archived")
		}
	}
	magnitude, err := money.Abs(r.Amount.Amount)
	if err != nil {
		return r, err
	}
	if magnitude == 0 {
		return r, errors.New("enter how much to transfer")
	}
	r.Amount.Amount = -magnitude
	r.CategoryID = ""
	return r, nil
}
