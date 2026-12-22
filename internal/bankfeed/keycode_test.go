// SPDX-License-Identifier: MIT

package bankfeed

import (
	"bytes"
	"errors"
	"testing"
)

func TestKeyCode(t *testing.T) {
	pair, err := GenerateInboxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	code := KeyCode(pair.Public)
	if got, err := ParseKeyCode(" " + code + "\n"); err != nil || !bytes.Equal(got, pair.Public) {
		t.Fatalf("ParseKeyCode = %x, %v", got, err)
	}
	other := byte('A')
	if code[10] == other {
		other = 'B'
	}
	for name, bad := range map[string]string{
		"empty": "", "no prefix": code[len(keyCodePrefix):], "cut short": code[:len(code)-1], "too long": code + "A",
		"one letter changed": code[:10] + string(other) + code[11:],
	} {
		if _, err := ParseKeyCode(bad); !errors.Is(err, ErrKeyCode) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
