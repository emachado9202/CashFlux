// SPDX-License-Identifier: MIT

package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strings"
	"testing"
	"time"
)

// The worked example of RFC 8291, Appendix A.
const (
	rfcPlaintext     = "When I grow up, I want to be a watermelon"
	rfcSenderPrivate = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcUAPrivate     = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"
	rfcUAPublic      = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcAuth          = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcSalt          = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcBody          = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
)

func mustDecode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEncryptMatchesRFC8291Example(t *testing.T) {
	sender, err := ecdh.P256().NewPrivateKey(mustDecode(t, rfcSenderPrivate))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encrypt(Subscription{P256DH: rfcUAPublic, Auth: rfcAuth}, []byte(rfcPlaintext), sender, mustDecode(t, rfcSalt))
	if err != nil {
		t.Fatal(err)
	}
	if want := mustDecode(t, rfcBody); !bytes.Equal(got, want) {
		t.Fatalf("body differs from the RFC's:\n got %s\nwant %s", b64.EncodeToString(got), rfcBody)
	}
}

// decrypt is what a browser does with a message: the receiving half of
// RFC 8291, written separately from encrypt so one cannot hide the other's
// mistake.
func decrypt(t *testing.T, body []byte, uaPrivate *ecdh.PrivateKey, auth []byte) []byte {
	t.Helper()
	if len(body) < 21 {
		t.Fatal("body shorter than its header")
	}
	salt, rs, idLen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != recordSize {
		t.Fatalf("record size = %d, want %d", rs, recordSize)
	}
	asPublicRaw, sealed := body[21:21+idLen], body[21+idLen:]
	asPublic, err := ecdh.P256().NewPublicKey(asPublicRaw)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := uaPrivate.ECDH(asPublic)
	if err != nil {
		t.Fatal(err)
	}
	prkKey, _ := hkdf.Extract(sha256.New, shared, auth)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(uaPrivate.PublicKey().Bytes())+string(asPublicRaw), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		t.Fatalf("browser could not open the message: %v", err)
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatal("last record is not marked with 0x02")
	}
	return plain[:len(plain)-1]
}

// browser is a subscription with the private half a real browser keeps.
func browser(t *testing.T, endpoint string) (Subscription, *ecdh.PrivateKey, []byte) {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return Subscription{Endpoint: endpoint, P256DH: b64.EncodeToString(priv.PublicKey().Bytes()), Auth: b64.EncodeToString(auth)}, priv, auth
}

func TestEncryptRoundTripAndFreshness(t *testing.T) {
	sub, priv, auth := browser(t, "")
	payload := []byte(`{"title":"3 new transactions at Chase"}`)
	first, err := Encrypt(sub, payload)
	if err != nil {
		t.Fatal(err)
	}
	if got := decrypt(t, first, priv, auth); !bytes.Equal(got, payload) {
		t.Fatalf("round trip = %q, want %q", got, payload)
	}
	second, err := Encrypt(sub, payload)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("two messages are identical: the sender key or salt was reused")
	}
	// The RFC's own body opens with the RFC's browser key, too.
	uaPrivate, err := ecdh.P256().NewPrivateKey(mustDecode(t, rfcUAPrivate))
	if err != nil {
		t.Fatal(err)
	}
	if got := decrypt(t, mustDecode(t, rfcBody), uaPrivate, mustDecode(t, rfcAuth)); string(got) != rfcPlaintext {
		t.Fatalf("RFC body opened as %q", got)
	}
}

func TestEncryptRefusesBadInput(t *testing.T) {
	sub, _, _ := browser(t, "")
	tests := []struct {
		name    string
		sub     Subscription
		payload []byte
		want    error
	}{
		{"payload too long", sub, make([]byte, MaxPayload+1), ErrPayload},
		{"key not base64", Subscription{P256DH: "***", Auth: sub.Auth}, nil, ErrSubscription},
		{"key not a point", Subscription{P256DH: b64.EncodeToString([]byte("short")), Auth: sub.Auth}, nil, ErrSubscription},
		{"auth wrong length", Subscription{P256DH: sub.P256DH, Auth: b64.EncodeToString([]byte("short"))}, nil, ErrSubscription},
		{"auth missing", Subscription{P256DH: sub.P256DH}, nil, ErrSubscription},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Encrypt(tt.sub, tt.payload); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := Encrypt(sub, make([]byte, MaxPayload)); err != nil {
		t.Fatalf("a payload at the limit was refused: %v", err)
	}
}

func TestAllowedEndpoint(t *testing.T) {
	tests := []struct {
		endpoint string
		want     bool
	}{
		{"https://web.push.apple.com/QGuQyavXutnMH", true},
		{"https://fcm.googleapis.com/fcm/send/abc:def", true},
		{"https://updates.push.services.mozilla.com/wpush/v2/gAAAA", true},
		{"https://wns2-par02p.notify.windows.com/w/?token=abc", true},
		{"http://web.push.apple.com/x", false},
		{"https://web.push.apple.com:8443/x", false},
		{"https://user@web.push.apple.com/x", false},
		{"https://push.apple.com.evil.example/x", false},
		{"https://evilpush.apple.com/x", false},
		{"https://.push.apple.com/x", false},
		{"https://fcm.googleapis.com.evil.example/x", false},
		{"https://127.0.0.1/x", false},
		{"https://localhost/x", false},
		{"https://169.254.169.254/latest/meta-data", false},
		{"", false},
		{"not a url", false},
	}
	for _, tt := range tests {
		if got := AllowedEndpoint(tt.endpoint); got != tt.want {
			t.Errorf("AllowedEndpoint(%q) = %v, want %v", tt.endpoint, got, tt.want)
		}
	}
}

func TestValidContact(t *testing.T) {
	for contact, want := range map[string]bool{
		"mailto:ops@example.com": true,
		"https://example.com":    true,
		"mailto:":                false,
		"http://example.com":     false,
		"example.com":            false,
		"":                       false,
	} {
		if got := ValidContact(contact); got != want {
			t.Errorf("ValidContact(%q) = %v, want %v", contact, got, want)
		}
	}
}

func TestKeysRoundTrip(t *testing.T) {
	keys, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	private, err := keys.Private()
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseKeys(private)
	if err != nil {
		t.Fatal(err)
	}
	if again.Public() != keys.Public() || len(mustDecode(t, keys.Public())) != 65 {
		t.Fatalf("public key changed across a round trip, or is not an uncompressed point: %q", again.Public())
	}
	if _, err := ParseKeys("not a key"); err == nil {
		t.Fatal("a malformed private key parsed")
	}
	if (Keys{}).Valid() {
		t.Fatal("empty keys report valid")
	}
}

func TestRequestIsSignedForThePushService(t *testing.T) {
	keys, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	sub, priv, auth := browser(t, "https://web.push.apple.com/abc123")
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	req, err := Request(sub, keys, "mailto:ops@example.com", Message{Payload: []byte("hello"), TTL: time.Hour, Topic: "bank"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "POST" || req.URL.String() != sub.Endpoint {
		t.Fatalf("request = %s %s", req.Method, req.URL)
	}
	for header, want := range map[string]string{"Content-Encoding": "aes128gcm", "TTL": "3600", "Topic": "bank"} {
		if got := req.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got := decrypt(t, body, priv, auth); string(got) != "hello" {
		t.Fatalf("body opened as %q", got)
	}

	authz := req.Header.Get("Authorization")
	token, key, ok := strings.Cut(strings.TrimPrefix(authz, "vapid t="), ", k=")
	if !strings.HasPrefix(authz, "vapid t=") || !ok || key != keys.Public() {
		t.Fatalf("Authorization = %q", authz)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(mustDecode(t, parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Aud != "https://web.push.apple.com" || claims.Sub != "mailto:ops@example.com" {
		t.Fatalf("claims = %+v", claims)
	}
	if life := time.Unix(claims.Exp, 0).Sub(now); life <= 0 || life > 24*time.Hour {
		t.Fatalf("token lives %v; a push service accepts at most 24h", life)
	}
	sig := mustDecode(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want r and s as 32 each", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&keys.private.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("token signature does not verify with the public key in the header")
	}
}

func TestRequestRefusesAnUnknownEndpoint(t *testing.T) {
	keys, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	sub, _, _ := browser(t, "https://internal.example/hook")
	if _, err := Request(sub, keys, "mailto:ops@example.com", Message{Payload: []byte("x")}, time.Now()); !errors.Is(err, ErrEndpoint) {
		t.Fatalf("err = %v, want ErrEndpoint", err)
	}
}
