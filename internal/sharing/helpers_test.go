// SPDX-License-Identifier: MIT

package sharing

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

// mustAccountKeys generates account keys or fails the test.
func mustAccountKeys(t testing.TB) *AccountKeys {
	t.Helper()
	k, err := GenerateAccountKeys()
	if err != nil {
		t.Fatalf("GenerateAccountKeys: %v", err)
	}
	t.Cleanup(k.Destroy)
	return k
}

// mustWorkspaceKeys returns a version-1 key and its rotated version-2 key.
func mustWorkspaceKeys(t testing.TB) (v1, v2 *keyring.WorkspaceKey) {
	t.Helper()
	v1, err := keyring.NewWorkspaceKey()
	if err != nil {
		t.Fatalf("NewWorkspaceKey: %v", err)
	}
	kr, err := keyring.NewKeyring(v1)
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	v2, err = kr.Rotate()
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	t.Cleanup(v1.Destroy)
	t.Cleanup(v2.Destroy)
	return v1, v2
}

// sameKey reports whether two workspace keys have equal identity and material.
func sameKey(a, b *keyring.WorkspaceKey) bool {
	return a.KeyID() == b.KeyID() && a.Version() == b.Version() && string(a.Material()) == string(b.Material())
}
