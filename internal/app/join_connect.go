// SPDX-License-Identifier: MIT

package app

// The join page's "connect" step turns sync on for the invitee and waits for
// the connection. Turning it on saves the preferences into the household, and
// that save refuses to run on a page whose copy of the household is older
// than the one saved on this device (another tab, or a background save,
// moved it on). Retrying on such a page can never succeed, so the page
// reloads to pick up the saved copy (the invitation is kept and resumes on
// /join), a bounded number of times, and then says so in plain English.

// joinConnectAction is what the join page does on one connect check.
type joinConnectAction string

const (
	// joinConnectWait waits for the connection that is already turned on.
	joinConnectWait joinConnectAction = "wait"
	// joinConnectEnable turns sync on (again).
	joinConnectEnable joinConnectAction = "enable"
	// joinConnectReload reloads the page to pick up the saved household.
	joinConnectReload joinConnectAction = "reload"
)

// joinConnectMaxReloads bounds the reloads, so a page that keeps finding a
// newer copy never reloads in a loop.
const joinConnectMaxReloads = 2

// joinConnectSlowAfter is how many failed or unanswered checks (about three
// seconds apart) pass before the page explains the delay.
const joinConnectSlowAfter = 10

// joinConnectFacts is what the join page knows on one connect check.
type joinConnectFacts struct {
	// SyncOn is true when sync is turned on with a server and a sign-in.
	SyncOn bool
	// Stale is true when this page's household is older than the saved one.
	Stale bool
	// Reloads counts the reloads already made for this invitation.
	Reloads int
	// Checks counts the connect checks made on this page so far.
	Checks int
}

// joinConnectPlan is the action to take and the message to show, as an
// i18n key ("" for none).
type joinConnectPlan struct {
	Action  joinConnectAction
	Message string
}

// nextJoinConnect decides one connect check.
func nextJoinConnect(f joinConnectFacts) joinConnectPlan {
	if f.Stale {
		if f.Reloads < joinConnectMaxReloads {
			return joinConnectPlan{Action: joinConnectReload}
		}
		return joinConnectPlan{Action: joinConnectWait, Message: "join.connectOtherTab"}
	}
	plan := joinConnectPlan{Action: joinConnectEnable}
	if f.SyncOn {
		plan.Action = joinConnectWait
	}
	if f.Checks >= joinConnectSlowAfter {
		plan.Message = "join.connectSlow"
	}
	return plan
}
