// Package config loads process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL        string
	Port               string
	JWTSecret          []byte
	GoogleClientIDs    []string
	AccessTokenTTL     time.Duration
	RefreshTokenTTL    time.Duration
	OrderAcceptTimeout time.Duration // 0 disables the accept-timeout job
	TrustProxy         bool
	StrikeLimit        int    // refused/not-found strikes before a customer is blocked at a shop
	CodeMaxAttempts    int    // wrong delivery codes before the rider is locked out
	EventsChannel      string // Postgres LISTEN/NOTIFY channel for realtime events
	UploadDir          string // where product photos are stored; empty disables uploads
	PublicURL          string // base URL used in upload links, e.g. https://api.example.com; empty: taken from the request
}

// LoadDB reads only what the CLIs (migrate, admin) need.
func LoadDB() (Config, error) {
	c := Config{DatabaseURL: os.Getenv("DATABASE_URL"), Port: os.Getenv("PORT")}
	if c.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	if c.Port == "" {
		c.Port = "8080"
	}
	return c, nil
}

// Load reads the full API configuration and fails fast on anything invalid.
func Load() (Config, error) {
	c, err := LoadDB()
	if err != nil {
		return Config{}, err
	}
	secret := os.Getenv("JWT_SECRET")
	if len(secret) < 32 {
		return Config{}, errors.New("JWT_SECRET is required and must be at least 32 bytes")
	}
	c.JWTSecret = []byte(secret)
	for _, id := range strings.Split(os.Getenv("GOOGLE_CLIENT_IDS"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			c.GoogleClientIDs = append(c.GoogleClientIDs, id)
		}
	}
	if c.AccessTokenTTL, err = duration("ACCESS_TOKEN_TTL", 15*time.Minute); err != nil {
		return Config{}, err
	}
	if c.RefreshTokenTTL, err = duration("REFRESH_TOKEN_TTL", 2160*time.Hour); err != nil {
		return Config{}, err
	}
	if c.OrderAcceptTimeout, err = duration("ORDER_ACCEPT_TIMEOUT", 60*time.Minute); err != nil {
		return Config{}, err
	}
	if v := os.Getenv("TRUST_PROXY"); v != "" {
		if c.TrustProxy, err = strconv.ParseBool(v); err != nil {
			return Config{}, fmt.Errorf("TRUST_PROXY: %w", err)
		}
	}
	if c.StrikeLimit, err = positiveInt("STRIKE_LIMIT", 3); err != nil {
		return Config{}, err
	}
	if c.CodeMaxAttempts, err = positiveInt("CODE_MAX_ATTEMPTS", 5); err != nil {
		return Config{}, err
	}
	if c.EventsChannel = os.Getenv("EVENTS_CHANNEL"); c.EventsChannel == "" {
		c.EventsChannel = "tazafy_orders"
	}
	c.UploadDir, c.PublicURL = os.Getenv("UPLOAD_DIR"), os.Getenv("PUBLIC_URL")
	if !channelRe.MatchString(c.EventsChannel) {
		return Config{}, errors.New("EVENTS_CHANNEL must match [a-z_][a-z0-9_]{0,62}")
	}
	return c, nil
}

var channelRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

func positiveInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s: must be a positive integer", key)
	}
	return n, nil
}

func duration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s: invalid duration %q", key, v)
	}
	return d, nil
}
