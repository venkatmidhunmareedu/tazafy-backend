// Command admin manages staff and rider accounts. Passwords are read from stdin, never flags.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/term"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/admin"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/config"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/db"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: admin list-merchants | create-merchant --name | create-staff | create-rider | make-admin --role owner|admin | set-password")
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	phone := fs.String("phone", "", "10-digit phone")
	name := fs.String("name", "", "display name")
	merchant := fs.String("merchant-id", "", "merchant UUID")
	role := fs.String("role", "", "owner|staff (create-staff) or owner|admin (make-admin)")
	_ = fs.Parse(args)

	cfg, err := config.LoadDB()
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	// Each command is one transaction tagged as the CLI for the activity log. Output is printed after commit.
	run := func(fn func(pgx.Tx) error) { check(admin.InTx(ctx, pool, fn)) }
	switch cmd {
	case "list-merchants":
		var ms []admin.Merchant
		run(func(tx pgx.Tx) (err error) { ms, err = admin.ListMerchants(ctx, tx); return })
		for _, m := range ms {
			fmt.Printf("%s  %s\n", m.ID, m.Name)
		}
	case "create-merchant":
		var id string
		run(func(tx pgx.Tx) (err error) { id, err = admin.CreateMerchant(ctx, tx, *name); return })
		fmt.Println(id)
	case "create-staff":
		pw := readPassword()
		run(func(tx pgx.Tx) error { return admin.CreateStaff(ctx, tx, *phone, *name, *merchant, *role, pw) })
		fmt.Println("ok")
	case "create-rider":
		pw := readPassword()
		run(func(tx pgx.Tx) error { return admin.CreateRider(ctx, tx, *phone, *name, pw) })
		fmt.Println("ok")
	case "make-admin":
		pw := readPassword()
		run(func(tx pgx.Tx) error { return admin.MakeAdmin(ctx, tx, *phone, *name, *role, pw) })
		fmt.Println("ok")
	case "set-password":
		pw := readPassword()
		run(func(tx pgx.Tx) error { return admin.SetPassword(ctx, tx, *phone, pw) })
		fmt.Println("ok")
	default:
		log.Fatalf("unknown command %q", cmd)
	}
}

// readPassword reads one line from stdin; on a terminal the typing is not echoed, piped input works for scripts.
func readPassword() string {
	fmt.Fprint(os.Stderr, "password (stdin): ")
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		pw, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			log.Fatal(err)
		}
		return string(pw)
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		log.Fatal(err)
	}
	return strings.TrimRight(line, "\r\n")
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
