// Package devcontrol shares local server discovery and authenticated requests
// between the dev CLI and MCP transports.
package devcontrol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devbrowser"
)

const Prefix = "/_cicadel/dev/"

type Discovery struct {
	PID       int       `json:"pid"`
	URL       string    `json:"url"`
	Token     string    `json:"token"`
	Dir       string    `json:"dir"`
	StartedAt time.Time `json:"started_at"`
}

func Path(root string) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "cicadel", "dev")
	if rel, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(rel) {
		return "", errors.New("dev cache must be outside the project")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(rel) {
		return "", errors.New("dev cache must be outside the project")
	}
	return filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(root)))), nil
}

// Discover resolves symlinks exactly as the publisher does. Read a fresh
// record on every call because a restart replaces the port and the token.
func Discover(dir string) (Discovery, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return Discovery{}, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return Discovery{}, err
	}
	path, err := Path(root)
	if err != nil {
		return Discovery{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Discovery{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		return Discovery{}, errors.New("unsafe dev discovery file")
	}
	data, err := os.ReadFile(path)
	var d Discovery
	if err != nil || json.Unmarshal(data, &d) != nil || d.Dir != root || d.Token == "" || d.PID <= 0 || d.PID > 1<<31-1 {
		return Discovery{}, errors.New("invalid dev discovery file")
	}
	process, err := os.FindProcess(d.PID)
	if err != nil {
		return Discovery{}, err
	}
	defer process.Release()
	// On Windows FindProcess itself checks that the process exists.
	if runtime.GOOS != "windows" {
		if err := process.Signal(syscall.Signal(0)); err != nil {
			return Discovery{}, err
		}
	}
	return d, nil
}

var client = http.Client{
	Transport:     &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext, IdleConnTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Do sends credentials only to a literal loopback address, without proxying
// or following redirects. The caller supplies the deadline.
func (d Discovery) Do(ctx context.Context, method, name string, q url.Values) (*http.Response, error) {
	return d.do(ctx, method, name, q, nil)
}

func (d Discovery) do(ctx context.Context, method, name string, q url.Values, body io.Reader) (*http.Response, error) {
	u, err := url.Parse(d.URL)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.Port() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid dev server address")
	}
	u.Path = Prefix + name
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+d.Token)
	req.Header.Set("Origin", "http://"+u.Host)
	return client.Do(req)
}

// Browser carries structured input in the authenticated POST body. Neither
// credentials nor step values belong in URLs or in proxy request history.
func (d Discovery) Browser(ctx context.Context, kind string, r devbrowser.Request) (devbrowser.Result, error) {
	var result devbrowser.Result
	if err := r.Validate(kind); err != nil {
		return result, err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := d.do(ctx, "POST", "browser/"+kind, nil, bytes.NewReader(data))
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		return result, fmt.Errorf("dev browser: %s: %s", res.Status, msg)
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 80<<20)).Decode(&result)
	return result, err
}
