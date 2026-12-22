package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// projectEnv is newEnv inside an empty project directory, without a
// terminal.
func projectEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.noTTY = true
	if err := os.MkdirAll(e.path("site/theme"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(e.path("site"))
	return e
}

func here(t *testing.T, out string) map[string]linkedServer {
	t.Helper()
	var list []linkedServer
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	by := map[string]linkedServer{}
	for _, s := range list {
		by[s.Link] = s
	}
	return by
}

func TestLinkAndServersHere(t *testing.T) {
	e := projectEnv(t)
	e.fails("haven link", "servers", "--here")

	e.ok("link", "production", "acme", "--path", "/srv/live")
	t.Chdir(e.path("site/theme"))
	e.ok("link", "staging", "acme") // updates the file above
	e.ok("link", "worker", "prod2") // the name says nothing, so the host's environment is written

	if _, err := os.Stat(e.path("site/theme/.haven")); err == nil {
		t.Error("link created a second file in the subdirectory")
	}
	want := `[production]
host = "web@acme.test"
path = "/srv/live"

[staging]
host = "web@acme.test"
path = "/var/www"

[worker]
host = "web@prod2.test"
environment = "production"
`
	if got := e.read("site/.haven"); got != want {
		t.Errorf(".haven:\n%s", got)
	}

	by := here(t, e.ok("servers", "--here"))
	if len(by) != 3 {
		t.Fatalf("got %+v", by)
	}
	if s := by["production"]; s.Name != "acme" || s.Path != "/srv/live" || s.RemotePath != "/var/www" || !s.Production || s.FilePrefix != "acme:" {
		t.Errorf("production = %+v", s)
	}
	if s := by["staging"]; s.Path != "/var/www" || s.Production {
		t.Errorf("staging = %+v", s)
	}
	if s := by["worker"]; s.Name != "prod2" || !s.Production {
		t.Errorf("worker = %+v", s)
	}
	e.fails("takes no query", "servers", "--here", "acme")
	e.fails("none of the others can be", "servers", "--here", "--tag", "wp")
}

func TestLinkReplace(t *testing.T) {
	e := projectEnv(t)
	e.ok("link", "staging", "acme")
	e.ok("link", "staging", "acme") // the same again is fine
	e.fails("--force", "link", "staging", "acme", "--path", "/other")
	e.ok("link", "staging", "acme", "--path", "/other", "--force")
	if got := e.read("site/.haven"); !strings.Contains(got, `"/other"`) || strings.Contains(got, "/var/www") {
		t.Errorf(".haven:\n%s", got)
	}
}

func TestLinkErrors(t *testing.T) {
	e := projectEnv(t)
	e.fails("pass a name and a host", "link", "staging")
	e.fails("not a valid link name", "link", "my:server", "acme")
	e.fails("no host matches", "link", "staging", "nothing")
	e.fails("ambiguous", "link", "staging", "pro")
	if _, err := os.Stat(e.path("site/.haven")); err == nil {
		t.Error("a failed link created the file")
	}
	e.write("site/.haven", "[staging]\n")
	e.fails("host is missing", "link", "production", "acme")
	e.fails("host is missing", "servers", "--here")
}

func TestLinkWarnings(t *testing.T) {
	e := projectEnv(t)
	for _, tt := range []struct{ name, host, want string }{
		{"staging", "prod", "keeps treating it as production"},
		{"production", "acme", "haven edit acme --env production"},
		{"live", "prod", ""},
		{"test", "acme", ""},
	} {
		_, stderr, err := e.runIn("", "link", tt.name, tt.host)
		if err != nil {
			t.Fatal(err)
		}
		if tt.want == "" && strings.Contains(stderr, "Warning:") || !strings.Contains(stderr, tt.want) {
			t.Errorf("link %s %s: %q, want %q", tt.name, tt.host, stderr, tt.want)
		}
	}
	// The file says staging; the user's database still wins.
	if !here(t, e.ok("servers", "--here"))["staging"].Production {
		t.Error("the link name took production away")
	}
}

func TestServersHereMissingHosts(t *testing.T) {
	e := projectEnv(t)
	e.write("site/.haven", `[staging]
host = "web@acme.test"
[production]
host = "web@x;id:2222"
path = "/srv/my site"
`)
	out, stderr, err := e.runIn("", "servers", "--here")
	if err != nil {
		t.Fatal(err)
	}
	if by := here(t, out); len(by) != 1 || by["staging"].Name != "acme" {
		t.Errorf("servers = %+v", by)
	}
	if want := `haven add 'x;id' 'web@x;id' --port 2222 --path '/srv/my site' --env production`; !strings.Contains(stderr, want) {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	if len(e.dialed) != 0 {
		t.Error("connected to a host")
	}

	e.write("site/.haven", "[production]\nhost = \"web@unknown.test\"\n")
	e.fails("none of the links", "servers", "--here")
	e.write("site/.haven", "")
	e.fails("has no links", "servers", "--here")
}
