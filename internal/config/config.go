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
	OSRMURL            string // e.g. http://tazafy-osrm:5000; empty: straight-line distances
	PublicURL          string // base URL used in upload links, e.g. https://api.example.com; empty: taken from the request

	AdminAlerts      bool          // run the admin push-alert job
	AlertInterval    time.Duration // how often alert conditions are checked
	AlertRetryWindow time.Duration // keep retrying a failed push this long, then log alert.failed
	ExpoPushURL      string        // Expo push API base URL
	ExpoAccessToken  string        // optional; only needed when the Expo project enforces push security
	StuckPlaced      time.Duration // a 'placed' order is stuck after this
	StuckReady       time.Duration // a 'ready' order with no accepted delivery is stuck after this
	StuckArrived     time.Duration // an 'arrived' delivery not completed is stuck after this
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
	c.OSRMURL = strings.TrimRight(os.Getenv("OSRM_URL"), "/")
	c.UploadDir, c.PublicURL = os.Getenv("UPLOAD_DIR"), os.Getenv("PUBLIC_URL")
	if !channelRe.MatchString(c.EventsChannel) {
		return Config{}, errors.New("EVENTS_CHANNEL must match [a-z_][a-z0-9_]{0,62}")
	}
	c.AdminAlerts = true
	if v := os.Getenv("ADMIN_ALERTS"); v != "" {
		if c.AdminAlerts, err = strconv.ParseBool(v); err != nil {
			return Config{}, fmt.Errorf("ADMIN_ALERTS: %w", err)
		}
	}
	for _, d := range []struct {
		dst *time.Duration
		key string
		def time.Duration
	}{
		{&c.AlertInterval, "ALERT_INTERVAL", time.Minute},
		{&c.AlertRetryWindow, "ALERT_RETRY_WINDOW", time.Hour},
		{&c.StuckPlaced, "ALERT_STUCK_PLACED", 15 * time.Minute},
		{&c.StuckReady, "ALERT_STUCK_READY", 20 * time.Minute},
		{&c.StuckArrived, "ALERT_STUCK_ARRIVED", 20 * time.Minute},
	} {
		if *d.dst, err = duration(d.key, d.def); err != nil {
			return Config{}, err
		}
		if *d.dst == 0 {
			return Config{}, fmt.Errorf("%s must be greater than 0", d.key)
		}
	}
	if c.ExpoPushURL = os.Getenv("EXPO_PUSH_URL"); c.ExpoPushURL == "" {
		c.ExpoPushURL = "https://exp.host/--/api/v2/push"
	}
	c.ExpoAccessToken = os.Getenv("EXPO_ACCESS_TOKEN")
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
