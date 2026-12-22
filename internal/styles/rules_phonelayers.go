// SPDX-License-Identifier: MIT

package styles

// registerRulesPhoneLayers keeps a phone from holding page-tall compositing
// layers. Three things made them, on every page:
//
//   - the tile entrance (wonder-bento-enter) fills forwards, so each tile keeps
//     a transform after it ends and stays a layer as tall as its content;
//   - cards revealed on scroll (.wonder-reveal) keep will-change for good;
//   - the page is a named view-transition element, so a route change snapshots
//     the whole page, however tall, and the page entrance animates it.
//
// A list tile on a phone is one column and many screens tall (Accounts with a
// few dozen accounts, the ledger), and an iPhone renders it at three device
// pixels per point. Leaving such a page for another stacks the old page's
// layers, the new page's and the snapshots; the system process that composites
// the screen ran out of memory and iOS closed the app. A phone gets none of
// these effects; wider screens keep them.
//
// It registers after the generated rules, which it overrides.
func registerRulesPhoneLayers() {
	ruleMedia(phoneMax, ".bento .w",
		animation("none"),
	)
	ruleMedia(phoneMax, "#cf-page-view.page-enter",
		animation("none"),
	)
	ruleMedia(phoneMax, "#cf-page-view",
		viewTransitionName("none"),
	)
	ruleMedia(phoneMax, ".wonder-reveal, .wonder-reveal.in-view",
		opacity("1 !important"),
		transform("none !important"),
		transition("none !important"),
		willChange("auto !important"),
	)
}
