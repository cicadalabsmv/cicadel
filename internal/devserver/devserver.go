// Package devserver rebuilds ordinary executables; no code is replaced in process.
package devserver

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/tailwind"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

type Options struct {
	Dir, Addr, Chrome         string
	HoldTimeout               time.Duration
	Interval, ShutdownTimeout time.Duration
	Output                    io.Writer
	AllowMutate               bool
}

func Command(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "browser", "screenshot", "snapshot", "check-page", "interact":
			return browserCommand(ctx, args, out)
		case "status", "errors", "logs", "requests":
			return queryCommand(ctx, args, out)
		}
	}
	flags := flag.NewFlagSet("dev", flag.ContinueOnError)
	flags.SetOutput(out)
	chrome := flags.String("chrome", "", "Chrome executable for browser tools")
	dir := flags.String("dir", ".", "project directory containing manage.go")
	allowMutate := flags.Bool("allow-mutate", false, "allow HTTP MCP browser interactions, dev restarts, UI builds during verification and file generation")
	interval := flags.Duration("interval", 30*time.Millisecond, "file polling and debounce interval")
	addr := flags.String("addr", "", "public loopback address (CICADEL_ADDRESS or 127.0.0.1:8000)")
	hold := flags.Duration("hold-timeout", 15*time.Second, "maximum wait for a ready application")
	timeout := flags.Duration("shutdown-timeout", 10*time.Second, "maximum time to drain the old server")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if flags.NArg() != 0 {
		return management.UsageError{Err: fmt.Errorf("dev takes no positional arguments")}
	}
	if *hold <= 0 {
		return management.UsageError{Err: fmt.Errorf("hold timeout must be positive")}
	}
	return Run(ctx, Options{Chrome: *chrome, AllowMutate: *allowMutate, Addr: *addr, HoldTimeout: *hold, Dir: *dir, Interval: *interval, ShutdownTimeout: *timeout, Output: out})
}

// lockedWriter serializes concurrent compiler/server output, including test buffers.
type lockedWriter struct {
	mu  sync.Mutex
	dst io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dst.Write(p)
}

// Run owns the public socket for the entire edit loop. Only the CLI imports this package.
func Run(ctx context.Context, options Options) (result error) {
	if options.HoldTimeout < 0 || options.Interval <= 0 || options.ShutdownTimeout <= 0 {
		return management.UsageError{Err: fmt.Errorf("development intervals and shutdown timeout must be positive")}
	}
	root, err := filepath.Abs(options.Dir)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	for _, name := range []string{"go.mod", "manage.go"} {
		if _, err = os.Stat(filepath.Join(root, name)); err != nil {
			return fmt.Errorf("dev requires %s in the project directory", name)
		}
	}
	output := options.Output
	if output == nil {
		output = io.Discard
	}
	out := &lockedWriter{dst: output}
	temp, err := os.MkdirTemp("", "cicadel-dev-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	if options.HoldTimeout == 0 {
		options.HoldTimeout = 15 * time.Second
	}
	listener, err := listen(options.Addr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	proxy := newProxy(root, options.HoldTimeout)
	proxy.allowMutate = options.AllowMutate
	proxy.browser.Chrome = options.Chrome
	defer proxy.browser.Close()
	cleanup, err := proxy.discover(listener.Addr().String())
	if err != nil {
		listener.Close()
		return err
	}
	defer cleanup()
	public := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	served := make(chan error, 1)
	go func() { served <- public.Serve(listener); cancel() }()
	defer func() {
		cancel()
		public.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			result = errors.Join(result, err)
		}
	}()
	fmt.Fprintf(out, "Development proxy listening on http://%s\n", listener.Addr())
	p := pipeline{root: root, temp: temp, out: out, timeout: options.ShutdownTimeout, proxy: proxy, watch: newTreeHasher(), buildCSS: tailwind.BuildReport}
	return p.run(ctx, options.Interval)
}

func listen(addr string) (net.Listener, error) {
	if addr == "" {
		addr = os.Getenv("CICADEL_ADDRESS")
	}
	if addr == "" {
		addr = "127.0.0.1:8000"
	}
	tcp, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		return nil, err
	}
	if !tcp.IP.IsLoopback() {
		return nil, management.UsageError{Err: fmt.Errorf("dev requires a loopback address, got %q", addr)}
	}
	return net.ListenTCP("tcp", tcp)
}
