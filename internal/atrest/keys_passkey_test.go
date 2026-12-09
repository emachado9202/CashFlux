// SPDX-License-Identifier: MIT

package atrest

import (
	"bytes"
	"errors"
	"testing"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

var (
	testCredential = []byte("credential-1")
	testPRFSalt    = bytes.Repeat([]byte{7}, 32)
	testPRFOutput  = bytes.Repeat([]byte{9}, 32)
)

// lockedWithPasscode returns a store whose keyring has App Lock enabled, plus
// a record sealed under its WDK.
func lockedWithPasscode(t *testing.T) (*memoryKeyStore, Envelope) {
	t.Helper()
	store := &memoryKeyStore{}
	s := openMemoryKeys(t, store)
	envelope, err := s.Seal("cashflux:dataset", []byte("household secret"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableAppLock("passcode"); err != nil {
		t.Fatal(err)
	}
	s.Lock()
	return store, envelope
}

func TestKeyServicePasskeyUnlocksAtColdBoot(t *testing.T) {
	store, envelope := lockedWithPasscode(t)
	s := openMemoryKeys(t, store)
	if err := s.AddPasskey(testCredential, testPRFSalt, testPRFOutput); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked service added a passkey: %v", err)
	}
	if err := s.UnlockPasscode("passcode"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPasskey(testCredential, testPRFSalt, testPRFOutput); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(keyStateBytes(t, store.state), testPRFOutput) {
		t.Fatal("PRF output was persisted")
	}
	s.Lock()

	coldBoot := openMemoryKeys(t, store)
	passkeys := coldBoot.Passkeys()
	if len(passkeys) != 1 || !bytes.Equal(passkeys[0].CredentialID, testCredential) || !bytes.Equal(passkeys[0].PRFSalt, testPRFSalt) {
		t.Fatalf("locked service did not expose the passkey for the gate: %+v", passkeys)
	}
	before := keyStateBytes(t, store.state)
	if err := coldBoot.UnlockPasskey(testCredential, bytes.Repeat([]byte{1}, 32)); !errors.Is(err, keyring.ErrUnwrapFailed) {
		t.Fatalf("wrong PRF output: %v", err)
	}
	if err := coldBoot.UnlockPasskey([]byte("other credential"), testPRFOutput); !errors.Is(err, keyring.ErrWrapNotFound) {
		t.Fatalf("unknown credential: %v", err)
	}
	if !bytes.Equal(before, keyStateBytes(t, store.state)) {
		t.Fatal("failed passkey unlock changed storage")
	}
	if err := coldBoot.UnlockPasskey(testCredential, testPRFOutput); err != nil {
		t.Fatal(err)
	}
	assertRecord(t, coldBoot, envelope)
}

func TestKeyServicePasskeyLifecycle(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*KeyService) error
	}{
		{"change passcode", func(s *KeyService) error { return s.ChangePasscode("new passcode") }},
		{"disable App Lock", (*KeyService).DisableAppLock},
		{"remove passkeys", (*KeyService).RemovePasskeys},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := lockedWithPasscode(t)
			s := openMemoryKeys(t, store)
			if err := s.UnlockPasscode("passcode"); err != nil {
				t.Fatal(err)
			}
			if err := s.AddPasskey(testCredential, testPRFSalt, testPRFOutput); err != nil {
				t.Fatal(err)
			}
			// Registering the same credential again replaces its wrap.
			if err := s.AddPasskey(testCredential, testPRFSalt, testPRFOutput); err != nil {
				t.Fatal(err)
			}
			if n := len(s.Passkeys()); n != 1 {
				t.Fatalf("re-registration kept %d passkey wraps, want 1", n)
			}
			if err := test.change(s); err != nil {
				t.Fatal(err)
			}
			if n := len(openMemoryKeys(t, store).Passkeys()); n != 0 {
				t.Fatalf("%s kept %d passkey wraps", test.name, n)
			}
		})
	}
	t.Run("requires App Lock", func(t *testing.T) {
		s := openMemoryKeys(t, &memoryKeyStore{})
		if err := s.AddPasskey(testCredential, testPRFSalt, testPRFOutput); !errors.Is(err, ErrInvalidKeyState) {
			t.Fatalf("passkey added without App Lock: %v", err)
		}
	})
}
