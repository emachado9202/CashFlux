// SPDX-License-Identifier: MIT

package sharedws

import (
	"errors"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/keyring"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

// Codec seals and opens one workspace's sync payloads, choosing between the
// shared envelope (cf2, under the workspace key) and the legacy passcode
// envelope (cf1).
//
//   - A workspace that is not shared writes and reads cf1 only.
//   - A shared workspace writes cf2 only; with no key it fails instead of
//     falling back to cf1.
//   - A shared workspace reads cf2. It reads cf1 only while AllowLegacy is
//     set, which is only ever true on an owner device catching up on the
//     history it wrote before sharing began; a member never reads cf1.
type Codec struct {
	Binding     Binding
	Chain       *KeyChain
	Shared      bool
	AllowLegacy bool
	Legacy      Sealer
	// Refresh, when set, reloads the key chain after a payload names a
	// version this device does not hold (the owner rotated the key).
	Refresh func() (*KeyChain, error)
}

// Seal encrypts plain for purpose.
func (c *Codec) Seal(purpose string, plain []byte) ([]byte, error) {
	if !c.Shared {
		if c.Legacy == nil {
			return nil, ErrNoPasscode
		}
		return c.Legacy.Seal(plain)
	}
	wk, err := c.Chain.Current()
	if err != nil {
		return nil, err
	}
	return sharing.SealPayload(wk, c.Binding.PayloadScope(purpose), plain)
}

// Open decrypts data sealed for one of purposes, trying each in order (the
// sync engine does not say whether a payload is a batch or a snapshot).
func (c *Codec) Open(data []byte, purposes ...string) ([]byte, error) {
	if !sharing.IsSharedEnvelope(data) {
		if c.Shared && !c.AllowLegacy {
			return nil, ErrDowngrade
		}
		if c.Legacy == nil {
			return nil, ErrNoPasscode
		}
		return c.Legacy.Open(data)
	}
	if c.Chain.Len() == 0 {
		if c.Refresh == nil {
			return nil, fmt.Errorf("%w: received a shared envelope", ErrNotShared)
		}
		chain, err := c.Refresh()
		if err != nil {
			return nil, fmt.Errorf("sharedws: load workspace keys: %w", err)
		}
		if chain.Len() == 0 {
			return nil, fmt.Errorf("%w: received a shared envelope", ErrNotShared)
		}
		c.Chain = chain
	}
	plain, err := c.openShared(data, purposes)
	if errors.Is(err, ErrUnknownKeyVersion) && c.Refresh != nil {
		chain, rerr := c.Refresh()
		if rerr != nil {
			return nil, fmt.Errorf("%w (refresh failed: %v)", err, rerr)
		}
		c.Chain = chain
		plain, err = c.openShared(data, purposes)
	}
	return plain, err
}

func (c *Codec) openShared(data []byte, purposes []string) ([]byte, error) {
	if len(purposes) == 0 {
		return nil, errors.New("sharedws: no payload purpose given")
	}
	lookup := func(v uint32) (*keyring.WorkspaceKey, error) { return c.Chain.Lookup(v) }
	var firstErr error
	for _, p := range purposes {
		plain, err := sharing.OpenPayload(lookup, c.Binding.PayloadScope(p), data)
		if err == nil {
			return plain, nil
		}
		if errors.Is(err, ErrUnknownKeyVersion) {
			return nil, err
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, firstErr
}
