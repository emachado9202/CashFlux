// SPDX-License-Identifier: MIT

package i18n

// catPickerKeys are the shared category picker's placeholder and the section
// headings it uses when a list offers both spending and income categories.
var catPickerKeys = Catalog{
	"catPicker.placeholder":  "Choose a category",
	"catPicker.groupExpense": "Spending",
	"catPicker.groupIncome":  "Income",
	"catPicker.groupOther":   "Other",
}

func init() {
	for key, value := range catPickerKeys {
		english[key] = value
	}
}
