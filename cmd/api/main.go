package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/config"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/db"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/httpapi"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	if cfg.UploadDir == "" {
		log.Print("warning: UPLOAD_DIR is empty, product photo upload is disabled")
	}
	if len(cfg.GoogleClientIDs) == 0 {
		log.Print("warning: GOOGLE_CLIENT_IDS is empty, Google sign-in will reject every token")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	svc := &service.Service{
		Pool:            pool,
		Tokens:          auth.Tokens{Secret: cfg.JWTSecret, TTL: cfg.AccessTokenTTL},
		Verifier:        &auth.Google{Audiences: cfg.GoogleClientIDs},
		RefreshTokenTTL: cfg.RefreshTokenTTL,
		StrikeLimit:     cfg.StrikeLimit,
		CodeMaxAttempts: cfg.CodeMaxAttempts,
		EventsChannel:   cfg.EventsChannel,
		OSRMURL:         cfg.OSRMURL,
		Stuck:           service.StuckThresholds{Placed: cfg.StuckPlaced, Ready: cfg.StuckReady, Arrived: cfg.StuckArrived},
	}
	hub := realtime.NewHub(cfg.DatabaseURL, cfg.EventsChannel)

	var jobs sync.WaitGroup
	jobs.Add(3)
	go func() {
		defer jobs.Done()
		hub.Run(ctx) // on ctx end it closes every event stream, so Shutdown does not wait on them
	}()
	go func() {
		defer jobs.Done()
		svc.RunAcceptTimeout(ctx, cfg.OrderAcceptTimeout, time.Minute, log.Printf)
	}()

	go func() {
		defer jobs.Done()
		if !cfg.AdminAlerts {
			return
		}
		svc.RunAdminAlerts(ctx, service.AlertConfig{ExpoURL: cfg.ExpoPushURL, ExpoToken: cfg.ExpoAccessToken, Interval: cfg.AlertInterval,
			RetryWindow: cfg.AlertRetryWindow}, log.Printf)
	}()

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           httpapi.New(svc, httpapi.Options{TrustProxy: cfg.TrustProxy, Ping: pool.Ping, Hub: hub, UploadDir: cfg.UploadDir, PublicURL: cfg.PublicURL}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	log.Printf("listening on :%s", cfg.Port)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	stop()
	jobs.Wait()
	log.Print("shutdown complete")
}
