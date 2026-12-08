// Command migrate runs goose migrations and the dev seed.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/config"
	"github.com/venkatmidhunmareedu/tazafy-backend/migrations"
	"github.com/venkatmidhunmareedu/tazafy-backend/seed"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: migrate up|down|status|seed")
		os.Exit(2)
	}
	cfg, err := config.LoadDB()
	if err != nil {
		log.Fatal(err)
	}
	conn, err := sql.Open("pgx", cfg.DatabaseURL)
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
		err = goose.Up(conn, ".")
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
