package upgrade

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"testing"
)

func info(version, sum string) *debug.BuildInfo {
	return &debug.BuildInfo{Path: CmdPath, Main: debug.Module{Path: ModulePath, Version: version, Sum: sum}}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		name, exe string
		bi        *debug.BuildInfo
		kind      string
		cmd       string
	}{
		{"cask", "/opt/homebrew/Caskroom/haven/2.8.1/haven", info("v2.8.1", ""), Homebrew, "brew upgrade --cask " + Cask},
		{"linuxbrew cask", "/home/linuxbrew/.linuxbrew/Caskroom/haven/2.8.1/haven", info("v2.8.1", ""), Homebrew, "brew upgrade --cask " + Cask},
		{"formula", "/opt/homebrew/Cellar/haven/2.8.1/bin/haven", info("v2.8.1", ""), Homebrew, "brew upgrade haven"},
		{"go install", "/Users/x/go/bin/haven", info("v2.8.1", "h1:abc="), GoInstall, "go install " + CmdPath + "@latest"},
		{"go install pseudo", "/Users/x/go/bin/haven", info("v2.8.2-0.20261215100000-abcdef123456", "h1:abc="), GoInstall, "go install " + CmdPath + "@latest"},
		{"checkout devel", "/Users/x/go/bin/haven", info("(devel)", ""), Source, ""},
		{"checkout dirty", "/Users/x/go/bin/haven", info("v2.8.1+dirty", ""), Source, ""},
		{"checkout between tags", "/Users/x/go/bin/haven", info("v2.8.2-0.20261215100000-abcdef123456", ""), Source, ""},
		{"no build info", "/usr/local/bin/haven", nil, Source, ""},
		{"release download", "/usr/local/bin/haven", info("v2.8.1", ""), Download, ""},
	}
	for _, c := range cases {
		in := Detect(c.exe, c.bi)
		if in.Kind != c.kind || strings.Join(in.Command, " ") != c.cmd {
			t.Errorf("%s: got %s %q, want %s %q", c.name, in.Kind, in.Command, c.kind, c.cmd)
		}
	}
}

func TestVersions(t *testing.T) {
	for _, c := range []struct {
		cur, latest  string
		newer, major bool
	}{
		{"v2.8.1", "v2.9.0", true, false},
		{"v2.8.1", "v2.8.1", false, false},
		{"v2.9.0", "v2.8.1", false, false},
		{"v2.9.0-rc.1", "v2.9.0", true, false},
		{"v2.8.2-0.20261215100000-abcdef123456", "v2.8.1", false, false},
		{"v2.8.1", "v3.0.0", true, true},
		{"(devel)", "v2.9.0", false, false},
	} {
		if got := Newer(c.cur, c.latest); got != c.newer {
			t.Errorf("Newer(%s, %s) = %v", c.cur, c.latest, got)
		}
		if got := NewMajor(c.cur, c.latest); got != c.major {
			t.Errorf("NewMajor(%s, %s) = %v", c.cur, c.latest, got)
		}
	}
	if got := strings.Join(MajorCommand("v3.0.0"), " "); got != "go install github.com/ProductionPanic/haven/v3/cmd/haven@latest" {
		t.Errorf("MajorCommand = %q", got)
	}
}

func TestLatest(t *testing.T) {
	var ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/ok":
			w.Write([]byte(`{"tag_name":"v2.9.0","html_url":"https://example.test/r"}`))
		case "/limited":
			w.WriteHeader(http.StatusForbidden)
		case "/bad":
			w.Write([]byte(`{"tag_name":"nightly"}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	r, err := Latest(ctx, srv.Client(), srv.URL+"/ok", "v2.8.1")
	if err != nil || r.Version != "v2.9.0" || r.URL != "https://example.test/r" {
		t.Errorf("Latest = %+v %v", r, err)
	}
	if ua != "haven/v2.8.1" {
		t.Errorf("User-Agent = %q", ua)
	}
	if _, err := Latest(ctx, srv.Client(), srv.URL+"/limited", "v2.8.1"); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("rate limit: %v", err)
	}
	if _, err := Latest(ctx, srv.Client(), srv.URL+"/bad", "v2.8.1"); err == nil {
		t.Error("bad tag accepted")
	}
}
