// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"encoding/base64"
	"testing"

	"github.com/monstercameron/CashFlux/internal/cryptobox"
	"github.com/monstercameron/CashFlux/internal/keyring"
	"github.com/monstercameron/CashFlux/internal/sharing"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// sealTestBlob gives text the format of a file that the app has sealed. The
// server has no key and looks at the format only.
func sealTestBlob(text string) []byte {
	return cryptobox.Marshal(cryptobox.Envelope{
		V: cryptobox.CurrentVersion, Alg: cryptobox.AlgAESGCM,
		Salt: base64.StdEncoding.EncodeToString([]byte("test-salt-16byte")),
		IV:   base64.StdEncoding.EncodeToString([]byte("test-iv-12by")), Cipher: base64.StdEncoding.EncodeToString([]byte(text)),
	})
}

func TestIsSealedBlob(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{"sealed under the passcode", sealTestBlob("receipt"), true},
		{"sealed for a shared household", []byte(sharing.EnvelopeMarker + "rest"), true},
		{"readable text", []byte("receipt"), false},
		{"readable text behind the first marker", []byte(cryptobox.EnvelopeMarker + "receipt"), false},
		{"nothing", nil, false},
	} {
		if got := isSealedBlob(tc.data); got != tc.want {
			t.Errorf("%s: sealed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The server must accept what the app's own sealing code makes for a shared
// household, not only the marker.
func TestIsSealedBlobAcceptsASharedFile(t *testing.T) {
	wk, err := keyring.NewWorkspaceKey()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sharing.SealPayload(wk, sharing.PayloadScope{ServerID: "srv", OwnerUserID: "owner", WorkspaceID: "w1", Purpose: sharing.PurposeBlob}, []byte("receipt"))
	if err != nil {
		t.Fatal(err)
	}
	if !isSealedBlob(sealed) {
		t.Error("a file sealed for a shared household was refused")
	}
}

// What a caller says about a file is not kept: the type and the name could tell
// the server what the sealed file holds.
func TestUploadKeepsNoTypeOrName(t *testing.T) {
	s, store := testBlobServer(t, Config{})
	seedTestWorkspace(t, store, "user-1", "w1")
	upload := func(data []byte) (string, error) {
		hash := hashOf(data)
		in := chunkedUpload(hash, "w1", int64(len(data)), "image/png", data, 16)
		in[0].Header.Name = "tax-return.pdf"
		return hash, s.UploadBlob(&fakeUploadStream{ctx: uploadCtx("user-1"), in: in})
	}
	hash, err := upload([]byte("readable receipt"))
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("readable upload: %v, want InvalidArgument", err)
	}
	if _, ok, err := store.GetBlob(hash); err != nil || ok {
		t.Errorf("a readable file was stored: ok=%v err=%v", ok, err)
	}
	hash, err = upload(sealTestBlob("receipt"))
	if err != nil {
		t.Fatalf("sealed upload: %v", err)
	}
	blob, ok, err := store.GetBlob(hash)
	if err != nil || !ok || blob.Mime != sealedBlobMIME || blob.Name != "" {
		t.Errorf("stored %+v, %v, %v; want no name and %s", blob, ok, err, sealedBlobMIME)
	}
}
