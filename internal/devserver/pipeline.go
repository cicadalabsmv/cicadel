package devserver

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/tailwind"
	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

// Accumulate independent steps so a static and a CSS edit in one save both apply.
type steps uint8

const (
	markup steps = 1 << iota
	css
	compile
	reload
	relaunch // Restart the ready binary without compiling.
	full     = markup | css | compile | reload
)

func classify(name string) steps {
	switch {
	case strings.HasSuffix(name, ".templ"), strings.HasSuffix(name, ".tsx"), strings.HasSuffix(name, "_templ.go"), name == "go.mod", name == "go.sum", name == tailwind.ConfigFile:
		return full
	case strings.HasSuffix(name, ".css"):
		return css
	case strings.HasSuffix(name, ".go"):
		return css | compile | reload // Go variant branches may contain Tailwind classes.
	case strings.Contains("/"+name, "/static/"):
		return reload
	default:
		return compile | reload
	}
}

type pipeline struct {
	root, temp string
	out        io.Writer
	terminal   io.Writer
	timeout    time.Duration
	proxy      *proxy
	watch      *treeHasher
	buildCSS   func(context.Context, string, bool) (tailwind.Report, error)
	live       *child
	draining   sync.WaitGroup
	generation int
	style      stylesheet
	embedded   map[string]string
}

func (p *pipeline) retire(c *child) {
	if c == nil {
		return
	}
	// A restart without compilation shares the executable with its successor.
	remove := p.live == nil || p.live == c || p.live.cmd.Path != c.cmd.Path
	p.draining.Go(func() {
		if err := c.stop(p.timeout); err != nil {
			fmt.Fprintln(p.out, err)
		}
		if remove {
			os.Remove(c.cmd.Path)
		}
	})
}

func (p *pipeline) run(ctx context.Context, interval time.Duration) error {
	p.terminal = p.out
	p.out = &logWriter{dst: p.terminal, b: &p.proxy.history, stream: "build"}
	defer func() { p.retire(p.live); p.draining.Wait() }()
	if _, err := p.watch.changes(p.root); err != nil {
		return err
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	pending := full
	var retry steps
	for ctx.Err() == nil {
		// Keep the gate closed if more files changed during generation/build.
		for pending != 0 && ctx.Err() == nil {
			more, failed, err := p.apply(ctx, pending|retry)
			if err != nil {
				return err
			}
			pending, retry = more, failed
		}
		var exited <-chan struct{}
		if p.live != nil {
			exited = p.live.done
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-exited:
				p.proxy.mu.Lock()
				p.proxy.childPID = 0
				p.proxy.mu.Unlock()
				// If rebuilding, leave the gate closed until the replacement
				// is ready. Otherwise show the exit until the next edit.
				if pending == 0 {
					p.fail(startupError, p.live.exitError(), "")
				}
				p.retire(p.live)
				p.live = nil
				exited = nil
				retry = full
			case plan := <-p.proxy.restart:
				p.proxy.begin()
				pending |= plan
				if p.live == nil {
					pending |= full
				}
				break wait
			case <-tick.C:
				changed, err := p.watch.changes(p.root)
				if err != nil {
					return err
				}
				// One quiet poll debounces the batch.
				if len(changed) == 0 {
					if pending != 0 {
						break wait
					}
					continue
				}
				if pending == 0 {
					p.proxy.begin()
				}
				for _, name := range changed {
					pending |= classify(name)
				}
			}
		}
	}
	return nil
}

func (p *pipeline) fail(state phase, err error, output string) {
	label := "Build"
	if state == startupError {
		label = "Startup"
	}
	fmt.Fprintf(p.out, "%s failed: %v\nWaiting for source changes.\n", label, err)
	p.proxy.fail(diagnose(p.root, state, err, output))
}

func (p *pipeline) apply(ctx context.Context, plan steps) (more, retry steps, err error) {
	scrub := verify.NewSecretScrubber(p.root).WithValues(p.proxy.token)
	p.proxy.history.mu.Lock()
	p.proxy.history.scrub = scrub
	p.proxy.history.mu.Unlock()
	written := make(map[string]bool)
	var log capture
	binary, buildErr := p.build(ctx, plan, written, &log)
	if binary != "" {
		defer func() {
			if p.live == nil || p.live.cmd.Path != binary {
				os.Remove(binary)
			}
		}()
	}
	changed, err := p.watch.changes(p.root)
	if err != nil {
		return 0, 0, err
	}
	for _, name := range changed {
		if !written[name] {
			more |= classify(name)
		}
	}
	if ctx.Err() != nil {
		return 0, 0, nil
	}
	if more != 0 {
		return more | plan, 0, nil
	}
	if buildErr != nil {
		p.fail(buildError, buildErr, log.finish())
		return 0, plan, nil
	}
	old := p.live
	if plan&relaunch != 0 && binary == "" {
		binary = old.cmd.Path
	}
	if binary != "" {
		var startup capture
		next, err := start(ctx, binary, p.root, &logWriter{dst: io.MultiWriter(p.terminal, &startup), b: &p.proxy.history, stream: "app", clean: scrub.Scrub}, p.timeout)
		output := startup.finish()
		if ctx.Err() != nil && err != nil {
			return 0, 0, nil
		}
		if err != nil {
			p.fail(startupError, err, output)
			return 0, plan, nil
		}
		p.live = next
	}
	assets := newAssets(p.root, p.watch.cache, p.style)
	if old != p.live {
		p.embedded = assets.files
	} else {
		// A deleted asset must 404 instead of falling through to its stale
		// embedded version until the next executable replaces the manifest.
		for url, file := range p.embedded {
			if _, ok := assets.files[url]; !ok {
				assets.files[url] = file
			}
		}
	}
	p.proxy.mu.Lock()
	p.proxy.binary = p.live.cmd.Path
	p.proxy.childPID = p.live.cmd.Process.Pid
	p.proxy.mu.Unlock()
	p.proxy.publish(p.live.addr, assets, plan&reload != 0)
	if old != p.live {
		p.retire(old)
		fmt.Fprintln(p.out, "Application started.")
	}
	return 0, 0, nil
}

func (p *pipeline) build(ctx context.Context, plan steps, written map[string]bool, log io.Writer) (string, error) {
	if plan&markup != 0 {
		report, err := uic.GenerateReport(p.root, false)
		if err != nil {
			return "", err
		}
		for _, file := range report.Written {
			rel, err := filepath.Rel(p.root, file)
			if err != nil {
				return "", err
			}
			written[filepath.ToSlash(rel)] = true
		}
	}
	if plan&css != 0 {
		p.style = stylesheet{}
		if tailwind.Exists(p.root) {
			report, err := p.buildCSS(ctx, p.root, false)
			if err != nil {
				return "", err
			}
			name := filepath.ToSlash(filepath.Clean(report.Output))
			written[name] = report.Changed
			data, err := os.ReadFile(filepath.Join(p.root, name))
			if err != nil {
				return "", err
			}
			p.style = stylesheet{name, data}
		}
	}
	if plan&compile == 0 {
		return "", nil
	}
	p.generation++
	binary := filepath.Join(p.temp, fmt.Sprintf("server-%d", p.generation))
	fmt.Fprintln(p.out, "Building application.")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	cmd.Dir = p.root
	output := &logWriter{dst: io.MultiWriter(p.terminal, log), b: &p.proxy.history, stream: "build"}
	defer output.finish()
	cmd.Stdout = output
	cmd.Stderr = cmd.Stdout
	return binary, cmd.Run()
}
