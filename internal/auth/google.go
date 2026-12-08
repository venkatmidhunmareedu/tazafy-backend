package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Verifier checks a Google ID token and returns the stable Google subject id.
type Verifier interface {
	Verify(ctx context.Context, idToken string) (sub string, err error)
}

const googleCertsURL = "https://www.googleapis.com/oauth2/v3/certs"

// Google verifies RS256 ID tokens against Google's published keys.
type Google struct {
	Audiences []string
	CertsURL  string // defaults to Google's; overridable in tests
	Client    *http.Client

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

func (g *Google) Verify(ctx context.Context, idToken string) (string, error) {
	var c jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(idToken, &c, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return g.key(ctx, kid)
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired())
	if err != nil {
		return "", err
	}
	if c.Issuer != "https://accounts.google.com" && c.Issuer != "accounts.google.com" {
		return "", errors.New("bad issuer")
	}
	ok := false
	for _, want := range g.Audiences {
		for _, have := range c.Audience {
			if want == have {
				ok = true
			}
		}
	}
	if !ok {
		return "", errors.New("bad audience")
	}
	if c.Subject == "" {
		return "", errors.New("missing sub")
	}
	return c.Subject, nil
}

func (g *Google) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if k, ok := g.keys[kid]; ok && time.Since(g.fetched) < time.Hour {
		return k, nil
	}
	// On a miss refetch, but at most once a minute so junk kids cannot hammer Google.
	if g.keys != nil && time.Since(g.fetched) < time.Minute {
		return nil, errors.New("unknown key id")
	}
	if err := g.fetch(ctx); err != nil {
		return nil, err
	}
	k, ok := g.keys[kid]
	if !ok {
		return nil, errors.New("unknown key id")
	}
	return k, nil
}

func (g *Google) fetch(ctx context.Context) error {
	url := g.CertsURL
	if url == "" {
		url = googleCertsURL
	}
	cl := g.Client
	if cl == nil {
		cl = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("certs: status %d", resp.StatusCode)
	}
	var set struct {
		Keys []struct{ Kid, Kty, N, E string } `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty != "RSA" || err1 != nil || err2 != nil {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	g.keys, g.fetched = keys, time.Now()
	return nil
}
