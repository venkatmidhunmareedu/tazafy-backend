package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
)

func TestPasswordHash_RoundTripAndSaltedAndMalformed(t *testing.T) {
	h1, _ := auth.HashPassword("hunter2hunter2")
	h2, _ := auth.HashPassword("hunter2hunter2")
	if h1 == h2 {
		t.Fatal("hashes must be salted")
	}
	if !auth.CheckPassword("hunter2hunter2", h1) || auth.CheckPassword("hunter2hunter3", h1) {
		t.Fatal("check failed")
	}
	for _, bad := range []string{"", "plain", "$argon2id$v=19$m=0,t=1,p=1$AA$AA", "$bcrypt$x$y$z$w"} {
		if auth.CheckPassword("x", bad) {
			t.Fatalf("malformed hash %q matched", bad)
		}
	}
}

func TestGoogleVerifier(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kid": "k1", "kty": "RSA",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	defer srv.Close()
	g := &auth.Google{Audiences: []string{"client-1"}, CertsURL: srv.URL}

	sign := func(m jwt.SigningMethod, k any, kid, iss, aud string, exp time.Duration) string {
		tok := jwt.NewWithClaims(m, jwt.RegisteredClaims{Issuer: iss, Audience: jwt.ClaimStrings{aud}, Subject: "sub-1",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(exp))})
		tok.Header["kid"] = kid
		s, err := tok.SignedString(k)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const iss = "https://accounts.google.com"
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	cases := []struct {
		name string
		tok  string
		ok   bool
	}{
		{"valid", sign(jwt.SigningMethodRS256, key, "k1", iss, "client-1", time.Hour), true},
		{"valid bare issuer", sign(jwt.SigningMethodRS256, key, "k1", "accounts.google.com", "client-1", time.Hour), true},
		{"wrong audience", sign(jwt.SigningMethodRS256, key, "k1", iss, "someone-else", time.Hour), false},
		{"wrong issuer", sign(jwt.SigningMethodRS256, key, "k1", "https://evil.example", "client-1", time.Hour), false},
		{"expired", sign(jwt.SigningMethodRS256, key, "k1", iss, "client-1", -time.Hour), false},
		{"signed by other key", sign(jwt.SigningMethodRS256, other, "k1", iss, "client-1", time.Hour), false},
		{"hmac confusion", sign(jwt.SigningMethodHS256, []byte("x"), "k1", iss, "client-1", time.Hour), false},
		{"unknown kid", sign(jwt.SigningMethodRS256, key, "zzz", iss, "client-1", time.Hour), false},
	}
	for _, c := range cases {
		sub, err := g.Verify(context.Background(), c.tok)
		if (err == nil) != c.ok || (c.ok && sub != "sub-1") {
			t.Errorf("%s: sub=%q err=%v, want ok=%v", c.name, sub, err, c.ok)
		}
	}
}
