// cicadel-models creates an explicit registry without connecting to a database.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"github.com/cicadalabsmv/cicadel/contrib/migrations/discovery"
	"os"
	"path/filepath"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	var c discovery.Config
	var output string
	var check bool
	flag.StringVar(&c.Directory, "dir", ".", "consumer module directory")
	flag.StringVar(&c.PackageName, "package", "modelregistry", "output package name")
	flag.StringVar(&c.Tags, "tags", "", "Go build tags")
	flag.StringVar(&output, "out", "modelregistry/models.gen.go", "generated registry file")
	flag.BoolVar(&check, "check", false, "fail if output differs; do not write")
	flag.Parse()
	c.Packages = flag.Args()
	data, err := discovery.Generate(context.Background(), c)
	if err != nil {
		return err
	}
	if check {
		old, err := os.ReadFile(output)
		if err != nil {
			return err
		}
		if !bytes.Equal(old, data) {
			return fmt.Errorf("stale model registry %s (check selected packages and build constraints)", output)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(output), 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(output), ".registry-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Chmod(f.Name(), 0644); err != nil {
		return err
	}
	return os.Rename(f.Name(), output)
}
