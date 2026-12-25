// SPDX-License-Identifier: MIT

package i18n

func init() {
	for key, text := range (Catalog{
		"replace.members":       "This file changes who may do what in this household. Ask an owner to open it.",
		"replace.sampleMembers": "The sample replaces everybody in this household. Only an owner can load it.",
		"replace.viewing":       "This household is open in a viewing role, so it cannot be replaced here.",
	}) {
		english[key] = text
	}
}
