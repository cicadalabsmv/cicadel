package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/codegen"
	"github.com/cicadalabsmv/cicadel/internal/docscli"
	"github.com/cicadalabsmv/cicadel/internal/scaffold"
	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

type mcpTestClient struct {
	t      *testing.T
	inW    *io.PipeWriter
	outR   *bufio.Reader
	errBuf *bytes.Buffer
	done   chan error
	cancel context.CancelFunc
}

func startTestServer(t *testing.T, dir string, allowMutate bool) *mcpTestClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var errBuf bytes.Buffer

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, Options{
			Dir:         dir,
			AllowMutate: allowMutate,
			In:          inR,
			Out:         outW,
			Err:         &errBuf,
		})
		_ = outW.Close()
	}()

	c := &mcpTestClient{
		t:      t,
		inW:    inW,
		outR:   bufio.NewReader(outR),
		errBuf: &errBuf,
		done:   done,
		cancel: cancel,
	}
	t.Cleanup(c.close)
	return c
}

func (c *mcpTestClient) close() {
	_ = c.inW.Close()
	c.cancel()
	if err := <-c.done; err != nil {
		c.t.Errorf("mcp server returned error: %v", err)
	}
}

func (c *mcpTestClient) sendRaw(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.inW, line+"\n"); err != nil {
		c.t.Fatalf("write request: %v", err)
	}
}

func (c *mcpTestClient) request(id any, method string, params any) rpcResponse {
	c.t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if id != nil {
		req["id"] = id
	}
	if params != nil {
		req["params"] = params
	}
	data, err := json.Marshal(req)
	if err != nil {
		c.t.Fatalf("marshal request: %v", err)
	}
	c.sendRaw(string(data))
	return c.readResponse()
}

func (c *mcpTestClient) notify(method string, params any) {
	c.t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	data, err := json.Marshal(req)
	if err != nil {
		c.t.Fatalf("marshal notification: %v", err)
	}
	c.sendRaw(string(data))
}

func (c *mcpTestClient) readResponse() rpcResponse {
	c.t.Helper()
	line, err := c.outR.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("read response: %v (stderr=%s)", err, c.errBuf.String())
	}
	var resp rpcResponse
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		c.t.Fatalf("unmarshal response %q: %v", line, err)
	}
	return resp
}

func decodeToolResult(t *testing.T, resp rpcResponse) CallToolResult {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", resp.Error)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var res CallToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal CallToolResult: %v\nraw=%s", err, raw)
	}
	if len(res.Content) == 0 {
		t.Fatalf("expected non-empty content in %+v", res)
	}
	return res
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeMinimalProject(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goMod := "module example.com/mcptest\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel v0.6.0\n\n" +
		"replace github.com/cicadalabsmv/cicadel => " + root + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/accounts => " + filepath.Join(root, "contrib/accounts") + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/migrations => " + filepath.Join(root, "contrib/migrations") + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/querygen => " + filepath.Join(root, "contrib/querygen") + "\n"
	writeTestFile(t, filepath.Join(dir, "go.mod"), goMod)
	writeTestFile(t, filepath.Join(dir, "hello.templ"), "package mcptest\n\ntempl Hello(name string) {\n\t<p>{ name }</p>\n}\n")
	writeTestFile(t, filepath.Join(dir, "components.go"), `package mcptest

import (
	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

type BadgeProps struct {
	Label string
}

type BadgeSlots struct {
	Icon ui.Content
}

var Badge = ui.Definition[BadgeProps, BadgeSlots]{
	Name: "mcptest:badge",
	Body: func(BadgeProps, BadgeSlots) templ.Component { return templ.NopComponent },
}
`)
	writeTestFile(t, filepath.Join(dir, "hello_test.go"), "package mcptest\n\nimport \"testing\"\n\nfunc TestHello(t *testing.T) {\n\t_ = Hello(\"world\")\n}\n")
	if err := uic.Generate(dir, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy: %s %v", out, err)
	}
	return dir
}

func TestMCPStdioRoundTripAndReadOnlyEnforcement(t *testing.T) {
	dir := makeMinimalProject(t)
	// Remove generated _templ.go so read-only verify detects staleness without mutating.
	if err := os.Remove(filepath.Join(dir, "hello_templ.go")); err != nil {
		t.Fatal(err)
	}

	c := startTestServer(t, dir, false)

	// 1. initialize (protocol negotiation) + notifications/initialized (no reply) + ping.
	initResp := c.request(1, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test-client", "version": "1.0.0"},
	})
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}
	initBytes, _ := json.Marshal(initResp.Result)
	var initRes initializeResult
	if err := json.Unmarshal(initBytes, &initRes); err != nil {
		t.Fatal(err)
	}
	if initRes.ProtocolVersion != DefaultProtocolVersion || initRes.ServerInfo.Name != "cicadel" {
		t.Fatalf("unexpected initialize result: %+v", initRes)
	}

	// Notification must NOT emit any response; ping immediately after gets id=2.
	c.notify("notifications/initialized", map[string]any{})
	pingResp := c.request(2, "ping", nil)
	if pingResp.Error != nil || string(pingResp.ID) != "2" {
		t.Fatalf("ping failed: %+v", pingResp)
	}

	// Negotiate unsupported version falls back to DefaultProtocolVersion; supported newer version echoes.
	fallbackResp := c.request(3, "initialize", map[string]any{"protocolVersion": "1999-01-01"})
	fallbackBytes, _ := json.Marshal(fallbackResp.Result)
	var fallbackInit initializeResult
	_ = json.Unmarshal(fallbackBytes, &fallbackInit)
	if fallbackInit.ProtocolVersion != DefaultProtocolVersion {
		t.Fatalf("expected fallback protocol version %s, got %s", DefaultProtocolVersion, fallbackInit.ProtocolVersion)
	}

	// 2. tools/list
	listResp := c.request(4, "tools/list", nil)
	if listResp.Error != nil {
		t.Fatalf("tools/list error: %+v", listResp.Error)
	}
	listBytes, _ := json.Marshal(listResp.Result)
	var listRes struct {
		Tools []ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(listBytes, &listRes); err != nil {
		t.Fatal(err)
	}
	gotNames := map[string]bool{}
	for _, tool := range listRes.Tools {
		gotNames[tool.Name] = true
	}
	for _, want := range []string{
		"cicadel_describe",
		"cicadel_routes",
		"cicadel_models",
		"cicadel_check",
		"cicadel_ui_list",
		"cicadel_docs",
		"cicadel_verify",
		"cicadel_generate",
		"cicadel_workflows",
		"cicadel_dev_status",
		"cicadel_dev_wait_ready",
		"cicadel_dev_errors",
		"cicadel_dev_logs",
		"cicadel_dev_requests",
		"cicadel_dev_restart",
		"cicadel_dev_screenshot", "cicadel_dev_dom_snapshot", "cicadel_dev_browser_check", "cicadel_dev_interact",
	} {
		if !gotNames[want] {
			t.Fatalf("missing tool %q in tools/list: %+v", want, listRes.Tools)
		}
	}

	// 3. cicadel_docs (list, get, search, unknown topic)
	docsList := decodeToolResult(t, c.request(5, "tools/call", map[string]any{
		"name":      "cicadel_docs",
		"arguments": map[string]any{"action": "list"},
	}))
	if docsList.IsError {
		t.Fatalf("cicadel_docs list error: %s", docsList.Content[0].Text)
	}
	var listPayload docscli.ListResult
	if err := json.Unmarshal([]byte(docsList.Content[0].Text), &listPayload); err != nil || len(listPayload.Topics) == 0 {
		t.Fatalf("invalid cicadel_docs list JSON: %v\n%s", err, docsList.Content[0].Text)
	}

	docsGet := decodeToolResult(t, c.request(6, "tools/call", map[string]any{
		"name":      "cicadel_docs",
		"arguments": map[string]any{"action": "get", "topic": "tutorial"},
	}))
	if docsGet.IsError {
		t.Fatalf("cicadel_docs get error: %s", docsGet.Content[0].Text)
	}
	var topicPayload docscli.TopicResult
	if err := json.Unmarshal([]byte(docsGet.Content[0].Text), &topicPayload); err != nil || !strings.Contains(topicPayload.Content, "# Your first application") {
		t.Fatalf("invalid cicadel_docs get payload: %v", err)
	}

	docsSearch := decodeToolResult(t, c.request(7, "tools/call", map[string]any{
		"name":      "cicadel_docs",
		"arguments": map[string]any{"action": "search", "query": "optimistic locking"},
	}))
	if docsSearch.IsError || !strings.Contains(docsSearch.Content[0].Text, "matches") {
		t.Fatalf("unexpected cicadel_docs search result: %+v", docsSearch)
	}

	docsMissing := decodeToolResult(t, c.request(8, "tools/call", map[string]any{
		"name":      "cicadel_docs",
		"arguments": map[string]any{"action": "get", "topic": "no-such-topic-xyz"},
	}))
	if !docsMissing.IsError {
		t.Fatalf("expected isError=true for missing docs topic: %+v", docsMissing)
	}

	// 4. cicadel_ui_list
	uiList := decodeToolResult(t, c.request(9, "tools/call", map[string]any{
		"name":      "cicadel_ui_list",
		"arguments": map[string]any{},
	}))
	if uiList.IsError {
		t.Fatalf("cicadel_ui_list error: %s", uiList.Content[0].Text)
	}
	var comps []uic.ComponentInfo
	if err := json.Unmarshal([]byte(uiList.Content[0].Text), &comps); err != nil {
		t.Fatalf("decode ui_list: %v\n%s", err, uiList.Content[0].Text)
	}
	if len(comps) != 1 || comps[0].Name != "mcptest:badge" || len(comps[0].Props) != 1 || len(comps[0].Slots) != 1 {
		t.Fatalf("unexpected ui_list components: %+v", comps)
	}

	// 5. cicadel_verify read-only enforcement
	// 5a. Omitting check_only forces CheckOnly: true and must NOT write hello_templ.go.
	verifyRO := decodeToolResult(t, c.request(10, "tools/call", map[string]any{
		"name":      "cicadel_verify",
		"arguments": map[string]any{"fast": true},
	}))
	if verifyRO.IsError {
		t.Fatalf("expected structured verify report even when stale: %+v", verifyRO)
	}
	var roReport verify.Report
	if err := json.Unmarshal([]byte(verifyRO.Content[0].Text), &roReport); err != nil {
		t.Fatalf("decode verify report: %v\n%s", err, verifyRO.Content[0].Text)
	}
	if roReport.OK || len(roReport.Diagnostics) == 0 || roReport.Diagnostics[0].Code != "UI_STALE" {
		t.Fatalf("expected UI_STALE in read-only verify: %+v", roReport)
	}
	if _, err := os.Stat(filepath.Join(dir, "hello_templ.go")); !os.IsNotExist(err) {
		t.Fatal("read-only cicadel_verify wrote hello_templ.go")
	}

	// 5b. Explicitly requesting check_only: false without --allow-mutate must be rejected.
	verifyMutateDenied := decodeToolResult(t, c.request(11, "tools/call", map[string]any{
		"name":      "cicadel_verify",
		"arguments": map[string]any{"check_only": false, "fast": true},
	}))
	if !verifyMutateDenied.IsError || !strings.Contains(verifyMutateDenied.Content[0].Text, "--allow-mutate") {
		t.Fatalf("expected read-only rejection for check_only=false: %+v", verifyMutateDenied)
	}

	// 6. Unknown method, unknown tool, invalid params, malformed JSON.
	unknownMethod := c.request(12, "resources/unknown", nil)
	if unknownMethod.Error == nil || unknownMethod.Error.Code != errCodeMethodNotFound {
		t.Fatalf("expected -32601 for unknown method, got %+v", unknownMethod)
	}
	unknownTool := c.request(13, "tools/call", map[string]any{"name": "does_not_exist", "arguments": map[string]any{}})
	if unknownTool.Error == nil || unknownTool.Error.Code != errCodeInvalidParams {
		t.Fatalf("expected -32602 for unknown tool, got %+v", unknownTool)
	}
	badArgs := c.request(14, "tools/call", map[string]any{
		"name":      "cicadel_docs",
		"arguments": map[string]any{"action": "list", "unexpected": true},
	})
	if badArgs.Error == nil || badArgs.Error.Code != errCodeInvalidParams {
		t.Fatalf("expected -32602 for unknown tool arg, got %+v", badArgs)
	}
	c.sendRaw("{not-valid-json")
	parseErr := c.readResponse()
	if parseErr.Error == nil || parseErr.Error.Code != errCodeParseError {
		t.Fatalf("expected -32700 for malformed JSON, got %+v", parseErr)
	}

	// 7. Flag-injection and path-traversal rejection.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"cicadel_routes", map[string]any{"app": "--evil"}},
		{"cicadel_routes", map[string]any{"app": "../other"}},
		{"cicadel_models", map[string]any{"app": "--live"}},
		{"cicadel_models", map[string]any{"app": "apps/items"}},
		{"cicadel_docs", map[string]any{"action": "get", "topic": "--list"}},
		{"cicadel_docs", map[string]any{"action": "get", "topic": "../go.mod"}},
		{"cicadel_verify", map[string]any{"test": "-exec=evil"}},
		{"cicadel_verify", map[string]any{"test": "../other"}},
		{"cicadel_verify", map[string]any{"test": "./...;echo"}},
	} {
		res := decodeToolResult(t, c.request("sec", "tools/call", map[string]any{
			"name":      tc.name,
			"arguments": tc.args,
		}))
		if !res.IsError {
			t.Fatalf("expected security rejection for %s(%v), got %+v", tc.name, tc.args, res)
		}
	}
}

func TestMCPAllowMutateBuildsUIAndRedactsSecrets(t *testing.T) {
	dir := makeMinimalProject(t)
	if err := os.Remove(filepath.Join(dir, "hello_templ.go")); err != nil {
		t.Fatal(err)
	}

	c := startTestServer(t, dir, true)
	// First verify with --allow-mutate enabled auto-builds hello_templ.go.
	res := decodeToolResult(t, c.request(1, "tools/call", map[string]any{
		"name":      "cicadel_verify",
		"arguments": map[string]any{"fast": true},
	}))
	if res.IsError {
		t.Fatalf("cicadel_verify error: %s", res.Content[0].Text)
	}
	var rep verify.Report
	if err := json.Unmarshal([]byte(res.Content[0].Text), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("expected allow-mutate verify to build UI and pass: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, "hello_templ.go")); err != nil {
		t.Fatalf("expected hello_templ.go to be generated: %v", err)
	}

	// Verify secret redaction across test output, env, and .env secrets.
	t.Setenv("CICADEL_SECRET_KEY", "mcp-super-secret-signing-key-999")
	t.Setenv("DATABASE_URL", "postgres://appuser:mcp-db-password-secret@127.0.0.1:5432/appdb?sslmode=disable")
	t.Setenv("CICADEL_SMTP_PASSWORD", "mcp-smtp-pass-secret-777")
	t.Setenv("OIDC_CLIENT_SECRET", "mcp-oidc-secret-888")
	writeTestFile(t, filepath.Join(dir, ".env"), "API_TOKEN=mcp-dotenv-token-555\n")
	writeTestFile(t, filepath.Join(dir, "leak_test.go"), `package mcptest

import (
	"os"
	"testing"
)

func TestLeakSecrets(t *testing.T) {
	t.Fatalf("secret=%s db=%s smtp=%s oidc=%s token=mcp-dotenv-token-555",
		os.Getenv("CICADEL_SECRET_KEY"),
		os.Getenv("DATABASE_URL"),
		os.Getenv("CICADEL_SMTP_PASSWORD"),
		os.Getenv("OIDC_CLIENT_SECRET"),
	)
}
`)

	leakRes := decodeToolResult(t, c.request(2, "tools/call", map[string]any{
		"name":      "cicadel_verify",
		"arguments": map[string]any{"test": "./..."},
	}))
	out := leakRes.Content[0].Text
	for _, secret := range []string{
		"mcp-super-secret-signing-key-999",
		"mcp-db-password-secret",
		"mcp-smtp-pass-secret-777",
		"mcp-oidc-secret-888",
		"mcp-dotenv-token-555",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("MCP tool output leaked secret %q:\n%s", secret, out)
		}
	}
	var failRep verify.Report
	if err := json.Unmarshal([]byte(out), &failRep); err != nil {
		t.Fatal(err)
	}
	if failRep.OK {
		t.Fatalf("expected verify failure from TestLeakSecrets: %+v", failRep)
	}
}

func TestGeneratedProjectMCPIntegration(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "mcpapp")
	if err := scaffold.Project(dest, "example.com/mcpapp"); err != nil {
		t.Fatal(err)
	}
	if err := scaffold.AppWithAPI(filepath.Join(dest, "apps", "items"), "items"); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dest, "project", "components.go"), `package project

import (
	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

type BannerProps struct {
	Title string
}

type BannerSlots struct {
	Actions ui.Content
}

var Banner = ui.Definition[BannerProps, BannerSlots]{
	Name: "project:banner",
	Body: func(BannerProps, BannerSlots) templ.Component { return templ.NopComponent },
}
`)

	t.Setenv("GOWORK", "off")
	if _, ok := os.LookupEnv("GOFLAGS"); !ok {
		t.Setenv("GOFLAGS", "-ldflags=-w")
	}
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	t.Setenv("CICADEL_SECRET_KEY", "mcp-generated-secret-key-never-leak-4321")
	t.Setenv("CICADEL_TEST_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "postgres://cicadel:mcp-generated-db-pass@127.0.0.1:5432/unused?sslmode=disable")

	runGo := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = os.Environ()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %s %v", args, out, err)
		}
	}
	runGo(
		"mod", "edit",
		"-replace=github.com/cicadalabsmv/cicadel="+root,
		"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"),
	)
	runGo("mod", "tidy")
	runGo("run", "manage.go", "makemigrations", "items", "--name", "initial")

	c := startTestServer(t, dest, false)
	initResp := c.request(1, "initialize", map[string]any{"protocolVersion": "2024-11-05"})
	if initResp.Error != nil {
		t.Fatalf("initialize: %+v", initResp.Error)
	}
	c.notify("notifications/initialized", nil)

	// 1. cicadel_describe (offline)
	descRes := decodeToolResult(t, c.request(2, "tools/call", map[string]any{
		"name":      "cicadel_describe",
		"arguments": map[string]any{"skip_db": true},
	}))
	if descRes.IsError {
		t.Fatalf("cicadel_describe failed: %s", descRes.Content[0].Text)
	}
	for _, secret := range []string{"mcp-generated-secret-key-never-leak-4321", "mcp-generated-db-pass"} {
		if strings.Contains(descRes.Content[0].Text, secret) {
			t.Fatalf("cicadel_describe leaked secret %q", secret)
		}
	}
	var manifest management.ProjectManifest
	if err := json.Unmarshal([]byte(descRes.Content[0].Text), &manifest); err != nil {
		t.Fatalf("decode describe: %v\n%s", err, descRes.Content[0].Text)
	}
	if manifest.Module != "example.com/mcpapp" || len(manifest.Models) != 1 || manifest.Models[0].App != "items" {
		t.Fatalf("unexpected describe manifest: %+v", manifest)
	}

	// 2. cicadel_routes
	routesRes := decodeToolResult(t, c.request(3, "tools/call", map[string]any{
		"name":      "cicadel_routes",
		"arguments": map[string]any{"app": "items", "skip_db": true},
	}))
	if routesRes.IsError {
		t.Fatalf("cicadel_routes failed: %s", routesRes.Content[0].Text)
	}
	var routes []management.RouteReport
	if err := json.Unmarshal([]byte(routesRes.Content[0].Text), &routes); err != nil || len(routes) == 0 {
		t.Fatalf("unexpected routes: err=%v out=%s", err, routesRes.Content[0].Text)
	}

	// 3. cicadel_models
	modelsRes := decodeToolResult(t, c.request(4, "tools/call", map[string]any{
		"name":      "cicadel_models",
		"arguments": map[string]any{"app": "items"},
	}))
	if modelsRes.IsError || !strings.Contains(modelsRes.Content[0].Text, `"app": "items"`) {
		t.Fatalf("unexpected cicadel_models: %+v", modelsRes)
	}

	// 4. cicadel_check
	checkRes := decodeToolResult(t, c.request(5, "tools/call", map[string]any{
		"name":      "cicadel_check",
		"arguments": map[string]any{"skip_db": true},
	}))
	if checkRes.IsError || !json.Valid([]byte(checkRes.Content[0].Text)) {
		t.Fatalf("unexpected cicadel_check: %+v", checkRes)
	}

	// 5. cicadel_ui_list
	uiRes := decodeToolResult(t, c.request(6, "tools/call", map[string]any{
		"name":      "cicadel_ui_list",
		"arguments": map[string]any{},
	}))
	if uiRes.IsError {
		t.Fatalf("cicadel_ui_list failed: %s", uiRes.Content[0].Text)
	}
	var comps []uic.ComponentInfo
	if err := json.Unmarshal([]byte(uiRes.Content[0].Text), &comps); err != nil {
		t.Fatal(err)
	}
	var hasBanner, hasKit bool
	for _, comp := range comps {
		if comp.Name == "project:banner" {
			hasBanner = true
		}
		if comp.Package == "github.com/cicadalabsmv/cicadel/pkg/ui/kit" && comp.Name == "kit:app_shell" {
			hasKit = true
		}
	}
	if !hasBanner || !hasKit {
		t.Fatalf("expected project:banner and kit:app_shell, got %+v", comps)
	}

	// 6. cicadel_docs
	docsRes := decodeToolResult(t, c.request(7, "tools/call", map[string]any{
		"name":      "cicadel_docs",
		"arguments": map[string]any{"action": "get", "topic": "cicadel-workflow"},
	}))
	if docsRes.IsError || !strings.Contains(docsRes.Content[0].Text, "skills/cicadel-workflow") {
		t.Fatalf("unexpected cicadel_docs: %+v", docsRes)
	}

	// 7. cicadel_verify (read-only offline with --skip-db --fast)
	verifyRes := decodeToolResult(t, c.request(8, "tools/call", map[string]any{
		"name":      "cicadel_verify",
		"arguments": map[string]any{"skip_db": true, "fast": true},
	}))
	if verifyRes.IsError {
		t.Fatalf("cicadel_verify failed: %s", verifyRes.Content[0].Text)
	}
	var rep verify.Report
	if err := json.Unmarshal([]byte(verifyRes.Content[0].Text), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("expected cicadel_verify OK=true on migrated offline project: %+v", rep)
	}

	// 8. cicadel_generate in read-only mode enforces DryRun: true and never writes files.
	genDry := decodeToolResult(t, c.request(9, "tools/call", map[string]any{
		"name": "cicadel_generate",
		"arguments": map[string]any{
			"kind":   "component",
			"target": "items:StatusPill",
			"props":  "Label:string",
		},
	}))
	if genDry.IsError {
		t.Fatalf("cicadel_generate dry-run failed: %s", genDry.Content[0].Text)
	}
	var dryReport codegen.GenerateReport
	if err := json.Unmarshal([]byte(genDry.Content[0].Text), &dryReport); err != nil {
		t.Fatalf("decode generate report: %v\n%s", err, genDry.Content[0].Text)
	}
	if !dryReport.DryRun || len(dryReport.Files) == 0 {
		t.Fatalf("expected DryRun=true report with planned files: %+v", dryReport)
	}
	if _, err := os.Stat(filepath.Join(dest, "apps", "items", "components_status_pill.go")); !os.IsNotExist(err) {
		t.Fatal("read-only cicadel_generate must not write files")
	}

	// Explicitly setting dry_run=false in read-only mode must be rejected.
	genDenied := decodeToolResult(t, c.request(10, "tools/call", map[string]any{
		"name": "cicadel_generate",
		"arguments": map[string]any{
			"kind":    "page",
			"target":  "items:Overview",
			"dry_run": false,
		},
	}))
	if !genDenied.IsError || !strings.Contains(genDenied.Content[0].Text, "--allow-mutate") {
		t.Fatalf("expected --allow-mutate rejection for dry_run=false: %+v", genDenied)
	}
	if _, err := os.Stat(filepath.Join(dest, "apps", "items", "page_overview.go")); !os.IsNotExist(err) {
		t.Fatal("rejected cicadel_generate wrote page_overview.go")
	}

	// Security & validation rejections for cicadel_generate.
	for _, args := range []map[string]any{
		{"kind": "component", "target": "../evil:StatusPill"},
		{"kind": "crud", "target": "items:Item", "shell": "app"},
		{"kind": "unknown", "target": "items:Item"},
	} {
		bad := decodeToolResult(t, c.request(11, "tools/call", map[string]any{
			"name":      "cicadel_generate",
			"arguments": args,
		}))
		if !bad.IsError {
			t.Fatalf("expected error for cicadel_generate(%v), got %+v", args, bad)
		}
	}
}

func TestMCPGenerateAllowMutate(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "mcpgen")
	if err := scaffold.Project(dest, "example.com/mcpgen"); err != nil {
		t.Fatal(err)
	}
	if err := scaffold.AppWithAPI(filepath.Join(dest, "apps", "items"), "items"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	cmd := exec.Command("go", "mod", "edit",
		"-replace=github.com/cicadalabsmv/cicadel="+root,
		"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"),
	)
	cmd.Dir = dest
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod edit: %s %v", out, err)
	}

	c := startTestServer(t, dest, true)
	_ = c.request(1, "initialize", map[string]any{"protocolVersion": "2024-11-05"})
	c.notify("notifications/initialized", nil)

	// Even under --allow-mutate, dry_run=true previews without writing.
	previewRes := decodeToolResult(t, c.request(2, "tools/call", map[string]any{
		"name": "cicadel_generate",
		"arguments": map[string]any{
			"kind":    "page",
			"target":  "items:Overview",
			"dry_run": true,
		},
	}))
	if previewRes.IsError {
		t.Fatalf("cicadel_generate dry_run=true error: %s", previewRes.Content[0].Text)
	}
	if _, err := os.Stat(filepath.Join(dest, "apps", "items", "page_overview.go")); !os.IsNotExist(err) {
		t.Fatal("dry_run=true under --allow-mutate must not write files")
	}

	// Default under --allow-mutate writes component files (including compiled _templ.go).
	compRes := decodeToolResult(t, c.request(3, "tools/call", map[string]any{
		"name": "cicadel_generate",
		"arguments": map[string]any{
			"kind":           "component",
			"target":         "items:StatusBadge",
			"props":          "Label:string",
			"component_kind": "card",
		},
	}))
	if compRes.IsError {
		t.Fatalf("cicadel_generate component error: %s", compRes.Content[0].Text)
	}
	var compRep codegen.GenerateReport
	if err := json.Unmarshal([]byte(compRes.Content[0].Text), &compRep); err != nil {
		t.Fatal(err)
	}
	if compRep.DryRun {
		t.Fatalf("expected DryRun=false under --allow-mutate: %+v", compRep)
	}
	for _, rel := range []string{
		"apps/items/components_status_badge.go",
		"apps/items/components_status_badge.templ",
		"apps/items/components_status_badge_templ.go",
		"apps/items/components_status_badge_test.go",
	} {
		if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected generated file %s: %v", rel, err)
		}
	}

	// CRUD generator writes views, templates, admin, api, and tests under --allow-mutate.
	crudRes := decodeToolResult(t, c.request(4, "tools/call", map[string]any{
		"name": "cicadel_generate",
		"arguments": map[string]any{
			"kind":   "crud",
			"target": "items:Record",
			"admin":  true,
			"api":    true,
		},
	}))
	if crudRes.IsError {
		t.Fatalf("cicadel_generate crud error: %s", crudRes.Content[0].Text)
	}
	for _, rel := range []string{
		"apps/items/views_record.go",
		"apps/items/admin_record.go",
		"apps/items/api_record.go",
		"apps/items/record_crud_test.go",
	} {
		if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected generated CRUD file %s: %v", rel, err)
		}
	}
}

func TestMCPCommandFlagsAndErrors(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	if err := Command(t.Context(), []string{"--help"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("mcp --help: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("mcp --help wrote to stdout: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "allow-mutate") {
		t.Fatalf("expected help output on stderr, got: %q", errOut.String())
	}

	for _, args := range [][]string{
		{"--unknown"},
		{"extra-positional"},
	} {
		out.Reset()
		errOut.Reset()
		err := Command(t.Context(), args, strings.NewReader(""), &out, &errOut)
		var usage management.UsageError
		if !errors.As(err, &usage) {
			t.Fatalf("args %v: expected UsageError, got %v", args, err)
		}
		if out.Len() != 0 {
			t.Fatalf("args %v wrote to stdout: %q", args, out.String())
		}
	}

	if _, err := NewServer(Options{Dir: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("expected error for missing directory")
	}
}

func TestMCPWorkflowsTool(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/mcpwf\n\ngo 1.26.12\n")
	writeTestFile(t, filepath.Join(dir, "apps", "orders", "views.go"), `package orders

import "net/http"

// cicadel:workflow ADMIN-01 role=admin cadence=daily
// As an admin, I want to review orders so that fulfillment stays accurate.
func HandleOrderList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func HandleUnannotated(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
`)
	writeTestFile(t, filepath.Join(dir, "apps", "orders", "urls.go"), `package orders

import "github.com/cicadalabsmv/cicadel/pkg/urls"

func URLs() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/orders", "orders:list", HandleOrderList),
		urls.Path("GET", "/unannotated", "orders:unannotated", HandleUnannotated),
	}
}
`)

	t.Setenv("CICADEL_SECRET_KEY", "mcp-workflows-secret-never-leak-777")
	writeTestFile(t, filepath.Join(dir, "videos", "manifest.json"), `{
  "generated_at": "2026-12-28T12:00:00Z",
  "reels": [
    {
      "role": "admin",
      "viewport": "desktop",
      "video_path": "admin.mp4",
      "poster_path": "admin.poster.png",
      "duration_ms": 5400,
      "width": 1280,
      "height": 800,
      "chapters": [
        {
          "workflow_id": "ADMIN-01",
          "title": "Review Orders mcp-workflows-secret-never-leak-777",
          "role": "admin",
          "module": "orders",
          "start_ms": 0,
          "end_ms": 5400,
          "duration_ms": 5400,
          "steps": [
            {"offset_ms": 500, "caption": "Open orders"}
          ]
        }
      ]
    }
  ]
}
`)

	c := startTestServer(t, dir, false)
	_ = c.request(1, "initialize", map[string]any{"protocolVersion": "2024-11-05"})
	c.notify("notifications/initialized", nil)

	// 1. Default read-only call: passes non-strict, includes video manifest summary, scrubs secrets, writes nothing.
	res := decodeToolResult(t, c.request(2, "tools/call", map[string]any{
		"name":      "cicadel_workflows",
		"arguments": map[string]any{},
	}))
	if res.IsError {
		t.Fatalf("cicadel_workflows error: %s", res.Content[0].Text)
	}
	if strings.Contains(res.Content[0].Text, "mcp-workflows-secret-never-leak-777") {
		t.Fatalf("cicadel_workflows leaked secret:\n%s", res.Content[0].Text)
	}
	if _, err := os.Stat(filepath.Join(dir, "agentdocs")); !os.IsNotExist(err) {
		t.Fatal("cicadel_workflows must be read-only and never write agentdocs")
	}

	var payload struct {
		OK      bool `json:"ok"`
		Strict  bool `json:"strict"`
		Summary struct {
			Workflows int `json:"workflows"`
			Warnings  int `json:"warnings"`
			Errors    int `json:"errors"`
		} `json:"summary"`
		Backfill *struct {
			UnconnectedViews int    `json:"unconnected_views"`
			Command          string `json:"command"`
		} `json:"backfill"`
		Videos *workflowVideosSummary `json:"videos"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &payload); err != nil {
		t.Fatalf("decode cicadel_workflows JSON: %v\n%s", err, res.Content[0].Text)
	}
	if !payload.OK || payload.Strict || payload.Summary.Workflows != 1 || payload.Summary.Warnings == 0 {
		t.Fatalf("unexpected non-strict workflow payload: %+v", payload)
	}
	if payload.Backfill == nil || payload.Backfill.UnconnectedViews != 1 || payload.Backfill.Command != "cicadel workflows backfill" {
		t.Fatalf("unexpected backfill summary in cicadel_workflows: %+v", payload.Backfill)
	}
	if payload.Videos == nil || payload.Videos.TotalReels != 1 || payload.Videos.TotalChapters != 1 || payload.Videos.Reels[0].Chapters[0].WorkflowID != "ADMIN-01" || payload.Videos.Reels[0].Chapters[0].Steps != 1 {
		t.Fatalf("unexpected video summary: %+v", payload.Videos)
	}

	// 2. Strict mode turns warnings into errors (OK=false) while remaining read-only.
	strictRes := decodeToolResult(t, c.request(3, "tools/call", map[string]any{
		"name":      "cicadel_workflows",
		"arguments": map[string]any{"strict": true, "video_dir": "no-such-videos"},
	}))
	if strictRes.IsError {
		t.Fatalf("expected structured JSON report in strict mode, got error: %s", strictRes.Content[0].Text)
	}
	var strictPayload struct {
		OK     bool                   `json:"ok"`
		Strict bool                   `json:"strict"`
		Videos *workflowVideosSummary `json:"videos"`
	}
	if err := json.Unmarshal([]byte(strictRes.Content[0].Text), &strictPayload); err != nil {
		t.Fatal(err)
	}
	if strictPayload.OK || !strictPayload.Strict || strictPayload.Videos != nil {
		t.Fatalf("unexpected strict payload: %+v", strictPayload)
	}

	// 3. Path traversal and symlink escape rejections on video_dir.
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "manifest.json"), `{"reels":[]}`)
	if err := os.Symlink(outside, filepath.Join(dir, "escape-link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	for _, badDir := range []string{
		"../outside",
		"videos/../../outside",
		"/etc",
		"--flag",
		"escape-link",
	} {
		badRes := decodeToolResult(t, c.request(4, "tools/call", map[string]any{
			"name":      "cicadel_workflows",
			"arguments": map[string]any{"video_dir": badDir},
		}))
		if !badRes.IsError {
			t.Fatalf("expected security rejection for video_dir=%q, got: %+v", badDir, badRes)
		}
	}
}
