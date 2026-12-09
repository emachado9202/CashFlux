// SPDX-License-Identifier: MIT

package sharing

import (
	"encoding/binary"
	"fmt"
)

// joinLengthPrefixed concatenates parts, each preceded by its 4-byte
// big-endian length, so no two different tuples encode to the same bytes.
// It matches the keyring package's canonical encoding.
func joinLengthPrefixed(parts ...[]byte) []byte {
	total := 0
	for _, p := range parts {
		total += 4 + len(p)
	}
	out := make([]byte, 0, total)
	var lenBuf [4]byte
	for _, p := range parts {
		if uint64(len(p)) > uint64(^uint32(0)) {
			panic("sharing: field exceeds 32-bit length prefix")
		}
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(p))) // #nosec G115 -- bounded above.
		out = append(out, lenBuf[:]...)
		out = append(out, p...)
	}
	return out
}

// splitLengthPrefixed decodes exactly want parts produced by
// joinLengthPrefixed, rejecting truncation and trailing bytes.
func splitLengthPrefixed(data []byte, want int) ([][]byte, error) {
	parts := make([][]byte, 0, want)
	rest := data
	for len(parts) < want {
		if len(rest) < 4 {
			return nil, fmt.Errorf("truncated length prefix")
		}
		n := binary.BigEndian.Uint32(rest[:4])
		rest = rest[4:]
		if uint64(n) > uint64(len(rest)) {
			return nil, fmt.Errorf("part length %d exceeds remaining %d bytes", n, len(rest))
		}
		parts = append(parts, rest[:n])
		rest = rest[n:]
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%d trailing bytes", len(rest))
	}
	return parts, nil
}

// uint32Bytes returns v as 4 big-endian bytes.
func uint32Bytes(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}

// clearBytes zeroes b in place.
func clearBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
