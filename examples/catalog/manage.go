package main

import (
	"context"
	"fmt"
	"github.com/cicadalabsmv/cicadel/examples/catalog/project"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := run(ctx); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run(ctx context.Context) error {
	if len(os.Args) == 2 && os.Args[1] == "hashpassword" {
		hash, e := security.HashPassword(os.Getenv("CICADEL_USER_PASSWORD"))
		if e != nil {
			return e
		}
		fmt.Println(hash)
		return nil
	}
	m, close, e := project.Build(ctx, os.Stdout)
	if e != nil {
		return e
	}
	defer close()
	return m.Run(ctx, os.Args[1:])
}
