package devserver

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/internal/mcp"
)

func newToken() string {
	var data [32]byte
	rand.Read(data[:])
	return hex.EncodeToString(data[:])
}

func (p *proxy) discover(addr string) (func(), error) {
	path, err := devcontrol.Path(p.root)
	if err != nil {
		return nil, err
	}
	p.addr = addr
	d := devcontrol.Discovery{PID: os.Getpid(), URL: "http://" + addr, Token: p.token, Dir: p.root, StartedAt: time.Now().UTC()}
	server, err := mcp.NewServer(mcp.Options{Dir: p.root, AllowMutate: p.allowMutate, DevServer: &d})
	if err != nil {
		return nil, err
	}
	p.mcp = server.HTTPHandler()
	f, err := os.CreateTemp(filepath.Dir(path), ".dev-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(d)
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return nil, err
	}
	return func() {
		var current devcontrol.Discovery
		data, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(data, &current) == nil && current.Token == d.Token {
			os.Remove(path)
		}
	}, nil
}

// Keep control resources independent of application Host allowlists. Even a
// permitted application domain must not expose them through DNS rebinding.
func (p *proxy) trusted(r *http.Request) bool {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(remote).IsLoopback() {
		return false
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		return false
	}
	if p.addr != "" {
		ip, bound, _ := net.SplitHostPort(p.addr)
		if (port != bound && !(port == "" && bound == "80")) || (!strings.EqualFold(host, "localhost") && host != ip) {
			return false
		}
	}
	for key, want := range map[string]string{"Origin": "http://" + r.Host, "Sec-Fetch-Site": "same-origin"} {
		values := r.Header.Values(key)
		if len(values) > 1 || len(values) == 1 && !strings.EqualFold(values[0], want) {
			return false
		}
	}
	return true
}

func (p *proxy) authorized(r *http.Request) bool {
	return len(r.Header.Values("Authorization")) == 1 && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+p.token)) == 1
}
