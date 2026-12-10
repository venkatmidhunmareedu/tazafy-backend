// Command migrate runs goose migrations, enables the API's database login and runs the dev seed.
//
// It connects as the owner/admin role: DATABASE_OWNER_URL, falling back to DATABASE_URL for single-user dev setups.
// The API container must never receive DATABASE_OWNER_URL.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/db"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/qaseed"
	"github.com/venkatmidhunmareedu/tazafy-backend/migrations"
	"github.com/venkatmidhunmareedu/tazafy-backend/seed"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: migrate up|down|status|roles|seed|seed-qa")
		os.Exit(2)
	}
	url := os.Getenv("DATABASE_OWNER_URL")
	if url == "" {
		url = os.Getenv("DATABASE_URL")
	}
	if url == "" {
		log.Fatal("DATABASE_OWNER_URL (or DATABASE_URL) is required")
	}
	var err error
	if os.Args[1] == "seed-qa" { // guards the host itself, before any connection
		if err := qaseed.Run(context.Background(), url, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	conn, err := sql.Open("pgx", url)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatal(err)
	}

	switch os.Args[1] {
	case "up":
		if err = goose.Up(conn, "."); err == nil {
			err = appLogin(conn, false)
		}
	case "roles":
		err = appLogin(conn, true)
	case "down":
		err = goose.Down(conn, ".")
	case "status":
		err = goose.Status(conn, ".")
	case "seed":
		_, err = conn.ExecContext(context.Background(), seed.SQL)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

// appLogin gives tazafy_app LOGIN and the password in APP_DB_PASSWORD. With required=false an unset password is
// skipped (dev/test, where one user runs everything).
func appLogin(conn *sql.DB, required bool) error {
	pw := os.Getenv("APP_DB_PASSWORD")
	if pw == "" {
		if required {
			return fmt.Errorf("APP_DB_PASSWORD is required")
		}
		log.Print("APP_DB_PASSWORD not set: tazafy_app login left unchanged")
		return nil
	}
	if err := db.EnsureLogin(context.Background(), conn, "tazafy_app", pw); err != nil {
		return err
	}
	log.Print("tazafy_app login enabled")
	return nil
}
