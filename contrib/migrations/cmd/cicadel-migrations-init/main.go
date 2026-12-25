package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/cicadalabsmv/cicadel/contrib/migrations/scaffold"
	"os"
	"strings"
)

func main() {
	var c scaffold.Config
	flag.StringVar(&c.Directory, "dir", ".", "consumer module root")
	flag.Func("app", "NAME=./PACKAGE (repeat)", func(s string) error {
		name, pkg, ok := strings.Cut(s, "=")
		if !ok {
			return fmt.Errorf("expected NAME=./PACKAGE")
		}
		c.Apps = append(c.Apps, scaffold.App{Name: name, Package: pkg})
		return nil
	})
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(1)
	}
	if err := scaffold.Create(context.Background(), c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
