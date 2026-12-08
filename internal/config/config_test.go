package config

import "testing"

func TestLoad_FailsFastOnShortSecretAndAppliesDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("JWT_SECRET", "too-short")
	if _, err := Load(); err == nil {
		t.Fatal("short JWT_SECRET accepted")
	}
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("GOOGLE_CLIENT_IDS", " a , b ,,")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.GoogleClientIDs) != 2 || c.AccessTokenTTL.Minutes() != 15 || c.RefreshTokenTTL.Hours() != 2160 || c.OrderAcceptTimeout.Minutes() != 60 || c.TrustProxy {
		t.Fatalf("defaults: %+v", c)
	}
	t.Setenv("ORDER_ACCEPT_TIMEOUT", "0")
	if c, _ = Load(); c.OrderAcceptTimeout != 0 {
		t.Fatal("0 should disable")
	}
	t.Setenv("ACCESS_TOKEN_TTL", "banana")
	if _, err := Load(); err == nil {
		t.Fatal("bad duration accepted")
	}
}

func TestLoad_StrikeLimitCodeAttemptsAndChannelDefaultsAndValidation(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	c, err := Load()
	if err != nil || c.StrikeLimit != 3 || c.CodeMaxAttempts != 5 || c.EventsChannel != "tazafy_orders" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	t.Setenv("STRIKE_LIMIT", "0")
	if _, err := Load(); err == nil {
		t.Fatal("STRIKE_LIMIT=0 accepted")
	}
	t.Setenv("STRIKE_LIMIT", "2")
	t.Setenv("EVENTS_CHANNEL", "bad channel;")
	if _, err := Load(); err == nil {
		t.Fatal("bad channel accepted")
	}
}
