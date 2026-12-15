package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/ProductionPanic/haven/v2/internal/upgrade"
)

// fakeUpgrade is an installed haven at exe with version, a GitHub API that
// reports latest, and upgrade commands that "install" after.
type fakeUpgrade struct {
	exe, version, sum string
	latest            string
	after             string // version haven --version reports after the upgrade
	ran               []string
	fail              bool
}

func (f *fakeUpgrade) deps(t *testing.T) *upgradeDeps {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":"https://example.test/releases/%s"}`, f.latest, f.latest)
	}))
	t.Cleanup(srv.Close)
	return &upgradeDeps{
		exe: func() (string, error) { return f.exe, nil },
		buildInfo: func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Path: upgrade.CmdPath, Main: debug.Module{Path: upgrade.ModulePath, Version: f.version, Sum: f.sum}}, true
		},
		api:    srv.URL,
		client: srv.Client(),
		run: func(_ context.Context, name string, args []string, stdout, _ io.Writer) error {
			if strings.HasSuffix(name, "haven") {
				fmt.Fprintf(stdout, "haven version %s\n", f.after)
				return nil
			}
			f.ran = append(f.ran, name+" "+strings.Join(args, " "))
			if f.fail {
				return errors.New("exit status 1")
			}
			return nil
		},
		lookPath: func(string) (string, error) { return "/opt/homebrew/bin/haven", nil },
	}
}

func upgradeRun(t *testing.T, f *fakeUpgrade, args ...string) (string, error) {
	t.Helper()
	e := newEnv(t)
	e.upgrade = f.deps(t)
	out, _, err := e.runIn("", append([]string{"upgrade"}, args...)...)
	return out, err
}

const caskExe = "/opt/homebrew/Caskroom/haven/2.8.1/haven"

func TestUpgradeHomebrew(t *testing.T) {
	f := &fakeUpgrade{exe: caskExe, version: "v2.8.1", latest: "v2.9.0", after: "v2.9.0"}
	out, err := upgradeRun(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.ran, "|") != "brew upgrade --cask productionpanic/tap/haven" {
		t.Errorf("ran = %q", f.ran)
	}
	for _, want := range []string{"v2.8.1 → v2.9.0 available (installed via Homebrew)", "running: brew upgrade --cask productionpanic/tap/haven", "haven is now v2.9.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	// brew didn't pick it up: suggest brew update
	f = &fakeUpgrade{exe: caskExe, version: "v2.8.1", latest: "v2.9.0", after: "v2.8.1"}
	if out, _ := upgradeRun(t, f); !strings.Contains(out, `run "brew update"`) {
		t.Errorf("no brew update hint:\n%s", out)
	}

	f = &fakeUpgrade{exe: caskExe, version: "v2.8.1", latest: "v2.9.0", fail: true}
	if _, err := upgradeRun(t, f); err == nil || !strings.Contains(err.Error(), "brew failed") {
		t.Errorf("failing brew: %v", err)
	}
}

func TestUpgradeUpToDateAndCheck(t *testing.T) {
	f := &fakeUpgrade{exe: caskExe, version: "v2.9.0", latest: "v2.9.0"}
	out, err := upgradeRun(t, f)
	if err != nil || !strings.Contains(out, "v2.9.0 is the newest version") || len(f.ran) != 0 {
		t.Errorf("up to date: %q %v %v", out, err, f.ran)
	}

	f = &fakeUpgrade{exe: caskExe, version: "v2.8.1", latest: "v2.9.0"}
	out, err = upgradeRun(t, f, "--check")
	if ExitCode(err) != 1 || !silent(err) || len(f.ran) != 0 || !strings.Contains(out, "upgrade with: brew upgrade") {
		t.Errorf("--check: %q %v %v", out, err, f.ran)
	}

	f = &fakeUpgrade{exe: "/Users/x/go/bin/haven", version: "v2.8.1", sum: "h1:x=", latest: "v2.9.0"}
	out, err = upgradeRun(t, f, "--json")
	var res upgradeResult
	if jerr := json.Unmarshal([]byte(out), &res); jerr != nil {
		t.Fatal(jerr)
	}
	if ExitCode(err) != 1 || !res.Available || res.Kind != "go" || res.Latest != "v2.9.0" ||
		strings.Join(res.Command, " ") != "go install "+upgrade.CmdPath+"@latest" || len(f.ran) != 0 {
		t.Errorf("--json: %+v %v", res, err)
	}
}

func TestUpgradeGoInstall(t *testing.T) {
	f := &fakeUpgrade{exe: "/Users/x/go/bin/haven", version: "v2.8.1", sum: "h1:x=", latest: "v2.9.0", after: "v2.9.0"}
	if _, err := upgradeRun(t, f); err != nil || strings.Join(f.ran, "|") != "go install "+upgrade.CmdPath+"@latest" {
		t.Errorf("go install: %v %q", err, f.ran)
	}

	// a new major version is only shown, never installed through the old path
	f = &fakeUpgrade{exe: "/Users/x/go/bin/haven", version: "v2.8.1", sum: "h1:x=", latest: "v3.0.0"}
	out, err := upgradeRun(t, f)
	if ExitCode(err) != 1 || len(f.ran) != 0 || !strings.Contains(out, "github.com/ProductionPanic/haven/v3/cmd/haven@latest") {
		t.Errorf("major: %q %v %q", out, err, f.ran)
	}
}

func TestUpgradeSourceAndDownload(t *testing.T) {
	f := &fakeUpgrade{exe: "/Users/x/go/bin/haven", version: "v2.8.1+dirty", latest: "v2.9.0"}
	out, err := upgradeRun(t, f)
	if ExitCode(err) != 1 || len(f.ran) != 0 || !strings.Contains(out, "built from source") || !strings.Contains(out, "git pull") {
		t.Errorf("source: %q %v %q", out, err, f.ran)
	}
	f = &fakeUpgrade{exe: "/Users/x/go/bin/haven", version: "(devel)", latest: "v2.9.0"}
	if out, err := upgradeRun(t, f); err != nil || !strings.Contains(out, "built from source; the newest release is v2.9.0") {
		t.Errorf("devel: %q %v", out, err)
	}

	f = &fakeUpgrade{exe: "/usr/local/bin/haven", version: "v2.8.1", latest: "v2.9.0"}
	out, err = upgradeRun(t, f)
	if ExitCode(err) != 1 || len(f.ran) != 0 || !strings.Contains(out, "https://example.test/releases/v2.9.0") || !strings.Contains(out, "replace /usr/local/bin/haven") {
		t.Errorf("download: %q %v %q", out, err, f.ran)
	}
}
