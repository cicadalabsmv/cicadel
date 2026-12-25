package main

import (
	"context"
	"fmt"
	"github.com/cicadalabsmv/cicadel/examples/articles/project"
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
	m, close, e := project.Build(ctx, os.Stdout)
	if e != nil {
		return e
	}
	defer close()
	return m.Run(ctx, os.Args[1:])
}
