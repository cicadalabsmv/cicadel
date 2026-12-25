package devbrowser

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPipeProtocol(t *testing.T) {
	response, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	request, sender, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer request.Close()
	defer writer.Close()
	c := &client{transport: newPipe(response, sender), incoming: make(chan message, 4), done: make(chan struct{})}
	defer c.close()
	go c.receive()
	// Split one event across writes, then batch a second session and response.
	io.WriteString(writer, `{"method":"Runtime.console`)
	io.WriteString(writer, `APICalled","sessionId":"one","params":{"type":"error","args":[{"value":"oops"}]}}`+"\x00"+`{"sessionId":"other","method":"Page.loadEventFired"}`+"\x00"+`{"id":1,"result":{"ok":true}}`+"\x00")
	p := &page{ctx: t.Context(), session: "one", c: c}
	var res struct{ OK bool }
	if err := p.call("Page.enable", nil, &res); err != nil || !res.OK || p.loaded || strings.Join(p.report.Console, "") != "oops" {
		t.Fatal(err, p.report)
	}
	data, err := bufio.NewReader(request).ReadBytes(0)
	var got message
	if err != nil || json.Unmarshal(data[:len(data)-1], &got) != nil || got.Method != "Page.enable" || got.ID != 1 || got.SessionID != "one" {
		t.Fatal(err, string(data))
	}
}

func TestNetworkPolicy(t *testing.T) {
	for _, external := range []bool{false, true} {
		p := policy{"http://127.0.0.1:8000", external}
		if !p.allow(p.origin+"/", true) || p.allow("https://example.com", false) != external || p.allow("https://example.com", true) {
			t.Fatal("origin policy")
		}
		for _, u := range []string{"file:///etc/hosts", "chrome://version", "about:blank", "data:text/html,hello", "http://localhost:81", "http://[::1]", "http://[::ffff:127.0.0.1]", "http://169.254.169.254", "http://metadata.google.internal", "http://10.0.0.1", "http://[fd00::1]", "http://192.168.1.2", "http://100.100.100.200", "http://user@127.0.0.1:8000"} {
			if p.allow(u, false) || p.allow(u, true) {
				t.Error("accepted", u)
			}
		}
		if conn, err := p.dial(t.Context(), "http", "localhost:8080"); err == nil {
			conn.Close()
			t.Fatal("localhost allowed")
		}
		for _, s := range []string{"//example.com", "/\\example.com", "data:text/plain,x", "file:/", "about:blank", "chrome://version"} {
			if _, err := p.target(s); err == nil {
				t.Error(s)
			}
		}
	}
}

func TestValidation(t *testing.T) {
	r := Request{Path: "/", Steps: make([]Step, 20)}
	for i := range r.Steps {
		r.Steps[i].Action = "wait_idle"
	}
	if err := r.Validate("interact"); err != nil {
		t.Fatal(err)
	}
	if r.Validate("snapshot") == nil {
		t.Fatal("steps on read-only operation")
	}
	r.Steps = append(r.Steps, r.Steps[0])
	if r.Validate("interact") == nil {
		t.Fatal("oversized interaction")
	}
	for _, s := range []Step{{Action: "eval"}, {Action: "click"}, {Action: "navigate", Path: "//host"}} {
		r.Steps = []Step{s}
		if r.Validate("interact") == nil {
			t.Fatal(s)
		}
	}
	for _, v := range []string{"0x0", "-2x23", "9000x3", "tablet,desktop", "phone"} {
		if (Request{Path: "/", Viewport: v}).Validate("snapshot") == nil {
			t.Fatal(v)
		}
	}
	for k, want := range map[string]Size{"desktop": {1280, 800}, "mobile": {390, 844}, "tablet": {768, 1024}, "375x700": {375, 700}} {
		if got, e := viewport(k); e != nil || got != want {
			t.Fatal(k)
		}
	}
}

func TestAXPrune(t *testing.T) {
	var nodes []axNode
	if err := json.Unmarshal([]byte(`[
 {"nodeId":"1","role":{"value":"RootWebArea"},"childIds":["2","5"]},
 {"nodeId":"2","role":{"value":"generic"},"backendDOMNodeId":15,"childIds":["3"]},
 {"nodeId":"3","role":{"value":"button"},"name":{"value":"Save"},"childIds":["4"]},
 {"nodeId":"4","role":{"value":"StaticText"},"name":{"value":"Save"}},
 {"nodeId":"5","role":{"value":"navigation"}}]`), &nodes); err != nil {
		t.Fatal(err)
	}
	for scope, want := range map[int]string{0: "button Save\nnavigation\n", 15: "button Save\n"} {
		if got, e := prune(nodes, scope); e != nil || got != want {
			t.Fatal(got, e)
		}
	}
	if _, err := prune(nodes, 33); err == nil {
		t.Fatal("missing selector")
	}
}

func TestInstaller(t *testing.T) {
	for _, name := range []string{"bin/chrome", "../escape"} {
		var archive bytes.Buffer
		z := zip.NewWriter(&archive)
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, "fixture")
		if err = z.Close(); err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		root := filepath.Join(tmp, "root")
		if err = unpack(bytes.NewReader(archive.Bytes()), tmp, root, "bad"); err == nil {
			t.Fatal("accepted invalid digest")
		}
		if _, err = os.Stat(root); !os.IsNotExist(err) {
			t.Fatal("extracted unverified archive")
		}
		err = unpack(bytes.NewReader(archive.Bytes()), tmp, root, fmt.Sprintf("%x", sha256.Sum256(archive.Bytes())))
		if (err != nil) != (name == "../escape") {
			t.Fatal(name, err)
		}
	}
}
