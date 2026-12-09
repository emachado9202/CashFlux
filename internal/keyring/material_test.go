// SPDX-License-Identifier: MIT

package keyring

import (
	"bytes"
	"errors"
	"testing"
)

func TestNewWorkspaceKeyFromMaterial(t *testing.T) {
	material := bytes.Repeat([]byte{7}, KeySize)
	tests := []struct {
		name     string
		version  uint32
		material []byte
		wantErr  bool
	}{
		{name: "valid", version: 3, material: material},
		{name: "zero version", version: 0, material: material, wantErr: true},
		{name: "short material", version: 1, material: material[:KeySize-1], wantErr: true},
		{name: "nil material", version: 1, material: nil, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wk, err := NewWorkspaceKeyFromMaterial(KeyID{9}, tt.version, tt.material)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidKey) {
					t.Fatalf("err = %v, want ErrInvalidKey", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if wk.Version() != tt.version || wk.KeyID() != (KeyID{9}) || !bytes.Equal(wk.Material(), tt.material) {
				t.Fatal("rebuilt key does not match its inputs")
			}
			tt.material[0] ^= 1
			if wk.Material()[0] == tt.material[0] {
				t.Fatal("material was not copied")
			}
			tt.material[0] ^= 1
		})
	}
}
