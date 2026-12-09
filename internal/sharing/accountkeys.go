// SPDX-License-Identifier: MIT

package sharing

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// Sizes of account key material.
const (
	// SignPublicKeySize is the size in bytes of an Ed25519 public key.
	SignPublicKeySize = ed25519.PublicKeySize
	// KEMPublicKeySize is the size in bytes of an X25519 public key.
	KEMPublicKeySize = 32
	// seedSize is the size of an Ed25519 seed and of an X25519 private key.
	seedSize = 32
)

// privateBundleMagic and privateBundleVersion head the MarshalPrivate
// format: magic ‖ version ‖ Ed25519 seed (32) ‖ X25519 private key (32).
const (
	privateBundleMagic   = "CFAK"
	privateBundleVersion = 1
	privateBundleSize    = len(privateBundleMagic) + 1 + 2*seedSize
)

// fingerprintDomain labels the fingerprint hash input.
const fingerprintDomain = "cfshare/fingerprint/v1"

// fingerprintBytes is how many bytes of the fingerprint hash are shown
// (80 bits, as five groups of four hex digits).
const fingerprintBytes = 10

// PublicKeys are an account's public keys: the Ed25519 key that verifies its
// signatures and the X25519 key that member wraps are sealed to. They are not
// secret and are published on the server.
type PublicKeys struct {
	// SignPublic is the 32-byte Ed25519 public key.
	SignPublic []byte
	// KEMPublic is the 32-byte X25519 public key.
	KEMPublic []byte
}

// Validate reports whether both keys are well-formed, returning an error
// matching ErrInvalidKeys if not.
func (p PublicKeys) Validate() error {
	if len(p.SignPublic) != SignPublicKeySize {
		return fmt.Errorf("%w: signing public key is %d bytes, want %d", ErrInvalidKeys, len(p.SignPublic), SignPublicKeySize)
	}
	if _, err := ecdh.X25519().NewPublicKey(p.KEMPublic); err != nil {
		return fmt.Errorf("%w: KEM public key: %v", ErrInvalidKeys, err)
	}
	return nil
}

// Fingerprint returns a short, human-comparable form of both public keys:
// the first 80 bits of SHA-256 over their canonical encoding, as five
// space-separated groups of four uppercase hex digits. Two people compare it
// out of band to confirm they hold each other's real keys.
func (p PublicKeys) Fingerprint() string {
	sum := sha256.Sum256(joinLengthPrefixed([]byte(fingerprintDomain), p.SignPublic, p.KEMPublic))
	digits := strings.ToUpper(hex.EncodeToString(sum[:fingerprintBytes]))
	groups := make([]string, 0, len(digits)/4)
	for i := 0; i < len(digits); i += 4 {
		groups = append(groups, digits[i:i+4])
	}
	return strings.Join(groups, " ")
}

// clone returns a deep copy of p.
func (p PublicKeys) clone() PublicKeys {
	return PublicKeys{SignPublic: append([]byte(nil), p.SignPublic...), KEMPublic: append([]byte(nil), p.KEMPublic...)}
}

// AccountKeys holds an account's private keys: an Ed25519 signing key and
// an X25519 KEM key. Call Destroy when locking. The zero value is not usable.
type AccountKeys struct {
	signSeed []byte
	kemSeed  []byte
	public   PublicKeys
}

// GenerateAccountKeys creates a fresh random account key pair.
func GenerateAccountKeys() (*AccountKeys, error) {
	raw := make([]byte, 2*seedSize)
	defer clearBytes(raw)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("sharing: generate account keys: %w", err)
	}
	return accountKeysFromSeeds(raw[:seedSize], raw[seedSize:])
}

// accountKeysFromSeeds builds account keys from an Ed25519 seed and an
// X25519 private key, copying both.
func accountKeysFromSeeds(signSeed, kemSeed []byte) (*AccountKeys, error) {
	if len(signSeed) != seedSize || len(kemSeed) != seedSize {
		return nil, fmt.Errorf("%w: seed sizes %d and %d, want %d", ErrInvalidKeys, len(signSeed), len(kemSeed), seedSize)
	}
	kem, err := ecdh.X25519().NewPrivateKey(kemSeed)
	if err != nil {
		return nil, fmt.Errorf("%w: KEM private key: %v", ErrInvalidKeys, err)
	}
	signPriv := ed25519.NewKeyFromSeed(signSeed)
	defer clearBytes(signPriv)
	signPub := append([]byte(nil), signPriv.Public().(ed25519.PublicKey)...)
	return &AccountKeys{
		signSeed: append([]byte(nil), signSeed...),
		kemSeed:  append([]byte(nil), kemSeed...),
		public:   PublicKeys{SignPublic: signPub, KEMPublic: kem.PublicKey().Bytes()},
	}, nil
}

// Public returns a copy of the account's public keys.
func (k *AccountKeys) Public() PublicKeys {
	if k == nil {
		return PublicKeys{}
	}
	return k.public.clone()
}

// Fingerprint returns the fingerprint of the account's public keys; see
// PublicKeys.Fingerprint.
func (k *AccountKeys) Fingerprint() string { return k.Public().Fingerprint() }

// Destroyed reports whether the keys are nil or have been destroyed.
func (k *AccountKeys) Destroyed() bool { return k == nil || k.signSeed == nil || k.kemSeed == nil }

// Destroy zeroes the private key material. The keys must not be used
// afterwards.
func (k *AccountKeys) Destroy() {
	if k == nil {
		return
	}
	clearBytes(k.signSeed)
	clearBytes(k.kemSeed)
	k.signSeed, k.kemSeed = nil, nil
}

// MarshalPrivate returns the private key bundle:
//
//	"CFAK" ‖ 0x01 ‖ Ed25519 seed (32) ‖ X25519 private key (32)
//
// It is secret: encrypt it (for example with the passcode cryptobox) before
// it leaves the device, and zero it when done. It returns nil for destroyed
// keys.
func (k *AccountKeys) MarshalPrivate() []byte {
	if k.Destroyed() {
		return nil
	}
	out := make([]byte, 0, privateBundleSize)
	out = append(out, privateBundleMagic...)
	out = append(out, privateBundleVersion)
	out = append(out, k.signSeed...)
	out = append(out, k.kemSeed...)
	return out
}

// UnmarshalAccountKeys parses a bundle produced by MarshalPrivate. It
// rejects any input that is not exactly the expected size, magic and
// version with an error matching ErrInvalidKeys. The input is not retained.
func UnmarshalAccountKeys(data []byte) (*AccountKeys, error) {
	if len(data) != privateBundleSize {
		return nil, fmt.Errorf("%w: private bundle is %d bytes, want %d", ErrInvalidKeys, len(data), privateBundleSize)
	}
	if string(data[:len(privateBundleMagic)]) != privateBundleMagic {
		return nil, fmt.Errorf("%w: private bundle has the wrong magic", ErrInvalidKeys)
	}
	body := data[len(privateBundleMagic):]
	if body[0] != privateBundleVersion {
		return nil, fmt.Errorf("%w: private bundle version %d is not supported", ErrInvalidKeys, body[0])
	}
	body = body[1:]
	return accountKeysFromSeeds(body[:seedSize], body[seedSize:])
}

// sign signs message with the account's Ed25519 key.
func (k *AccountKeys) sign(message []byte) ([]byte, error) {
	if k.Destroyed() {
		return nil, fmt.Errorf("%w: account keys have been destroyed", ErrInvalidKeys)
	}
	priv := ed25519.NewKeyFromSeed(k.signSeed)
	defer clearBytes(priv)
	return ed25519.Sign(priv, message), nil
}

// kemPrivate returns the account's X25519 private key.
func (k *AccountKeys) kemPrivate() (*ecdh.PrivateKey, error) {
	if k.Destroyed() {
		return nil, fmt.Errorf("%w: account keys have been destroyed", ErrInvalidKeys)
	}
	priv, err := ecdh.X25519().NewPrivateKey(k.kemSeed)
	if err != nil {
		return nil, fmt.Errorf("%w: KEM private key: %v", ErrInvalidKeys, err)
	}
	return priv, nil
}
