// Package qaseed resets a LOCAL dev database to a fixed, known state for UI (Maestro) tests.
//
// Run refuses to touch any database whose host is not localhost or 127.0.0.1. It connects as the owner role.
package qaseed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/admin"
	"github.com/venkatmidhunmareedu/tazafy-backend/migrations"
)

// Guard returns an error unless every host in the connection string is localhost or 127.0.0.1.
func Guard(url string) error {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return fmt.Errorf("seed-qa: cannot parse database URL: %w", err)
	}
	hosts := []string{cfg.Host}
	for _, f := range cfg.Fallbacks {
		hosts = append(hosts, f.Host)
	}
	for _, h := range hosts {
		if h != "localhost" && h != "127.0.0.1" {
			return fmt.Errorf("seed-qa: refusing to run: database host %q is not localhost/127.0.0.1", h)
		}
	}
	return nil
}

// Run guards, migrates up, resets all data and inserts the fixtures. It prints what it did to out.
func Run(ctx context.Context, url string, out io.Writer) error {
	if err := Guard(url); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	cfg, _ := pgx.ParseConfig(url)
	fmt.Fprintf(out, "seed-qa: target %s:%d/%s\n", cfg.Host, cfg.Port, cfg.Database)

	if err := migrateUp(url); err != nil {
		return err
	}
	fmt.Fprintln(out, "migrations: up to date")

	if err := Seed(ctx, pool); err != nil {
		return err
	}
	fmt.Fprintln(out, "reset: truncated all business tables and activity_log (append-only trigger restored and verified)")
	return report(ctx, pool, out)
}

// Seed truncates every data table and inserts the fixtures. The schema must already be migrated.
func Seed(ctx context.Context, pool *pgxpool.Pool) error {
	if err := Reset(ctx, pool); err != nil {
		return err
	}
	return admin.InTx(ctx, pool, func(tx pgx.Tx) error { return apply(ctx, tx, time.Now()) })
}

// Reset truncates every table of the current schema except goose's version table. activity_log is append-only,
// so its truncate trigger is disabled and re-enabled inside the same transaction (the disable is never visible to
// other sessions and rolls back with the transaction). All append-only triggers are verified enabled afterwards.
func Reset(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select quote_ident(tablename) from pg_tables
			where schemaname = current_schema() and tablename <> 'goose_db_version' order by tablename`)
		if err != nil {
			return err
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(tables) == 0 {
			return errors.New("no tables found: run migrations first")
		}
		if _, err := tx.Exec(ctx, `alter table activity_log disable trigger append_only_activity_log_truncate`); err != nil {
			return fmt.Errorf("disable append-only trigger (owner connection required): %w", err)
		}
		list := ""
		for i, t := range tables {
			if i > 0 {
				list += ", "
			}
			list += t
		}
		if _, err := tx.Exec(ctx, `truncate `+list+` restart identity cascade`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `alter table activity_log enable trigger append_only_activity_log_truncate`); err != nil {
			return err
		}
		var bad int
		if err := tx.QueryRow(ctx, `select count(*) from pg_trigger where tgrelid = 'activity_log'::regclass and not tgisinternal
			and tgname like 'append_only%' and tgenabled <> 'O'`).Scan(&bad); err != nil {
			return err
		}
		if bad != 0 {
			return errors.New("activity_log append-only triggers are not enabled")
		}
		return nil
	})
}

func migrateUp(url string) error {
	conn, err := sql.Open("pgx", url)
	if err != nil {
		return err
	}
	defer conn.Close()
	goose.SetLogger(goose.NopLogger())
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.Up(conn, ".")
}

func report(ctx context.Context, pool *pgxpool.Pool, out io.Writer) error {
	var users, shops, riders, products, orders, deliveries, events int
	err := pool.QueryRow(ctx, `select (select count(*) from users), (select count(*) from merchants), (select count(*) from riders),
		(select count(*) from products), (select count(*) from orders), (select count(*) from deliveries), (select count(*) from activity_log)`).
		Scan(&users, &shops, &riders, &products, &orders, &deliveries, &events)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "inserted: %d users, %d shops, %d riders, %d products, %d orders, %d deliveries (activity_log rows: %d)\n",
		users, shops, riders, products, orders, deliveries, events)
	fmt.Fprintln(out, "\nrole\tname\tphone\tpassword")
	for _, a := range Accounts {
		pw := a.Password
		if pw == "" {
			pw = "-"
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", a.Role, a.Name, a.Phone, pw)
	}
	return nil
}
