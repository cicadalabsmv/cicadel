package testrunner

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunner(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	if err := os.WriteFile("go.mod", []byte("module example.com/runnerfixture\n\ngo 1.26.12\n"), 0600); err != nil {
		t.Fatal(err)
	}
	source := `package fixture
import("os";"testing")
func TestPass(t *testing.T){t.Run("child",func(t *testing.T){t.Log("observable output")})}
func TestFail(t *testing.T){t.Fatal("intentional regression")}
func TestSkip(t *testing.T){t.Skip("missing integration")}
func TestIntegration(t *testing.T){if os.Getenv("CICADEL_TEST_REQUIRE_INTEGRATION")!="1"{t.Fatal("integration not required")}}
`
	if err := os.WriteFile("fixture_test.go", []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		args    []string
		fail    bool
		skipped int
	}{
		{"pass", []string{"--strict", "--", "-run", "^TestPass$", "./..."}, false, 0},
		{"fail", []string{"--", "-run", "^TestFail$", "./..."}, true, 0},
		{"skip", []string{"--", "-run", "^TestSkip$", "./..."}, false, 1},
		{"strict-skip", []string{"--strict", "--", "-run", "^TestSkip$", "./..."}, true, 1},
		{"empty", []string{"--strict", "--", "-run", "^Nothing$", "./..."}, true, 0},
		{"integration", []string{"--require-integration", "--", "-run", "^TestIntegration$", "./..."}, false, 0},
		{"json", []string{"--", "-json", "-run", "^TestPass$", "./..."}, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			path := filepath.Join(dir, tc.name+".json")
			args := append([]string{"--report", path}, tc.args...)
			err := Run(t.Context(), args, &out, &stderr)
			if (err != nil) != tc.fail {
				t.Fatalf("error=%v; output=%s; stderr=%s", err, &out, &stderr)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var report Report
			if err = json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if report.Passed == tc.fail || report.Skipped != tc.skipped || report.Version != 1 {
				t.Fatalf("bad report: %+v", report)
			}
			if tc.name == "json" {
				decoder := json.NewDecoder(&out)
				var event Event
				if err := decoder.Decode(&event); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	// Build failures must still produce a failed report even without test events.
	if err := os.WriteFile("broken.go", []byte("package fixture\ninvalid syntax"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := Run(t.Context(), []string{"--report", "broken.json", "./..."}, &out, &stderr); err == nil {
		t.Fatal("build failure passed")
	}
	data, err := os.ReadFile("broken.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"passed": false`) {
		t.Fatal(string(data))
	}
}

func TestOptions(t *testing.T) {
	if _, _, _, _, err := options([]string{"--report"}); err == nil {
		t.Fatal("missing path accepted")
	}
	_, _, _, args, err := options([]string{"--", "-race", "./..."})
	if err != nil || len(args) != 2 {
		t.Fatal(args, err)
	}
}
