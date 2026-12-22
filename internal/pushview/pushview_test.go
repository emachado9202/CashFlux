// SPDX-License-Identifier: MIT

package pushview

import "testing"

func TestStateOfAndReconcile(t *testing.T) {
	on := Browser{Supported: true, Permission: "granted", Endpoint: "https://push/1", Key: "K"}
	server := Server{SignedIn: true, Enabled: true, PublicKey: "K", Subscribed: true}
	with := func(change func(*Browser, *Server)) (Browser, Server) {
		b, s := on, server
		change(&b, &s)
		return b, s
	}
	tests := []struct {
		name   string
		change func(*Browser, *Server)
		state  State
		action Action
	}{
		{"registered device", func(*Browser, *Server) {}, StateOn, ActionNone},
		{"never turned on", func(b *Browser, s *Server) { b.Permission, b.Endpoint, b.Key, s.Subscribed = "default", "", "", false }, StateOff, ActionNone},
		{"turned off, permission kept", func(b *Browser, s *Server) { b.Endpoint, b.Key, s.Subscribed = "", "", false }, StateOff, ActionNone},
		{"server lost the row", func(_ *Browser, s *Server) { s.Subscribed = false }, StateOff, ActionRegister},
		{"server changed its key", func(_ *Browser, s *Server) { s.PublicKey, s.Subscribed = "K2", false }, StateOff, ActionResubscribe},
		{"key changed but row matches endpoint", func(_ *Browser, s *Server) { s.PublicKey = "K2" }, StateOff, ActionResubscribe},
		{"browser does not report its key", func(b *Browser, _ *Server) { b.Key = "" }, StateOn, ActionNone},
		{"no reported key, server lost the row", func(b *Browser, s *Server) { b.Key, s.Subscribed = "", false }, StateOff, ActionRegister},
		{"signed out", func(_ *Browser, s *Server) { s.SignedIn = false }, StateSignedOut, ActionNone},
		{"sync turned off", func(_ *Browser, s *Server) { s.SignedIn, s.SyncOff = false, true }, StateSyncOff, ActionNone},
		{"sync flag ignored while syncing", func(_ *Browser, s *Server) { s.SyncOff = true }, StateOn, ActionNone},
		{"server not set up", func(_ *Browser, s *Server) { s.Enabled, s.PublicKey, s.Subscribed = false, "", false }, StateServerOff, ActionNone},
		{"iPhone in Safari", func(b *Browser, s *Server) { *b = Browser{NeedsInstall: true}; s.Subscribed = false }, StateNeedsInstall, ActionNone},
		{"browser without push", func(b *Browser, s *Server) { *b = Browser{}; s.Subscribed = false }, StateUnsupported, ActionNone},
		{"person blocked notifications", func(b *Browser, _ *Server) { b.Permission = "denied" }, StateBlocked, ActionNone},
		{"signed out outranks unsupported", func(b *Browser, s *Server) { *b = Browser{}; s.SignedIn = false }, StateSignedOut, ActionNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, s := with(tt.change)
			if got := StateOf(b, s); got != tt.state {
				t.Errorf("StateOf = %v, want %v", got, tt.state)
			}
			if got := Reconcile(b, s); got != tt.action {
				t.Errorf("Reconcile = %v, want %v", got, tt.action)
			}
		})
	}
}

func TestStateMessagesAndToggle(t *testing.T) {
	seen := map[string]State{}
	for st := StateOff; st <= StateSyncOff; st++ {
		key := st.MessageKey()
		if other, dup := seen[key]; dup {
			t.Errorf("states %v and %v share the message %q", other, st, key)
		}
		seen[key] = st
		if want := st == StateOff || st == StateOn; st.CanTurnOn() != want {
			t.Errorf("CanTurnOn(%v) = %v", st, st.CanTurnOn())
		}
		if want := st == StateSignedOut || st == StateSyncOff; st.Waiting() != want {
			t.Errorf("Waiting(%v) = %v", st, st.Waiting())
		}
	}
}
