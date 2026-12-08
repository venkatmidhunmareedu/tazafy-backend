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

	"golang.org/x/term"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/admin"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/config"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/db"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: admin list-merchants | create-merchant --name | create-staff | create-rider | set-password")
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	phone := fs.String("phone", "", "10-digit phone")
	name := fs.String("name", "", "display name")
	merchant := fs.String("merchant-id", "", "merchant UUID")
	role := fs.String("role", "", "owner|staff")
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

	switch cmd {
	case "list-merchants":
		ms, err := admin.ListMerchants(ctx, pool)
		check(err)
		for _, m := range ms {
			fmt.Printf("%s  %s\n", m.ID, m.Name)
		}
	case "create-merchant":
		id, err := admin.CreateMerchant(ctx, pool, *name)
		check(err)
		fmt.Println(id)
	case "create-staff":
		check(admin.CreateStaff(ctx, pool, *phone, *name, *merchant, *role, readPassword()))
		fmt.Println("ok")
	case "create-rider":
		check(admin.CreateRider(ctx, pool, *phone, *name, readPassword()))
		fmt.Println("ok")
	case "set-password":
		check(admin.SetPassword(ctx, pool, *phone, readPassword()))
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
