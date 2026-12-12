// SPDX-License-Identifier: MIT

package i18n

// debtConvertKeys holds the notices shown when older debts are moved to the way new
// debts are kept, where a purchase on a card adds to what you owe.
var debtConvertKeys = Catalog{
	"debtConvert.done": "We fixed how %s counts purchases: each one now adds to what you owe.",                                                               // %s = account names
	"debtConvert.held": "We left %s as it was, because some of its entries could be read either way. Purchases on it may still lower what it shows you owe.", // %s = account names
}

func init() {
	for k, v := range debtConvertKeys {
		english[k] = v
	}
}
