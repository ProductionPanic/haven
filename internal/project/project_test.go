package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProductionPanic/haven/v2/internal/store"
)

func write(t *testing.T, dir, text string) string {
	t.Helper()
	p := filepath.Join(dir, FileName)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFind(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Find(deep); !errors.Is(err, ErrNotFound) {
		t.Errorf("without a file: %v", err)
	}
	want := write(t, root, "")
	// A directory called .haven is not a project file.
	if err := os.Mkdir(filepath.Join(deep, FileName), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := Find(deep); err != nil || got != want {
		t.Errorf("Find = %q, %v; want %q", got, err, want)
	}
	near := write(t, filepath.Join(root, "a"), "")
	if got, _ := Find(deep); got != near {
		t.Errorf("Find = %q, want the nearest, %q", got, near)
	}
}

func TestLoad(t *testing.T) {
	f, err := Load(write(t, t.TempDir(), `
version = 2
[staging]
host = "web@staging.example.com:2222"
path = "/var/www"
future = ["x"]
[production]
host = "web@example.com"
[six]
host = "web@[::1]:2200"
environment = "production"
[bare]
host = "example.com"
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Link{
		{Name: "staging", User: "web", Hostname: "staging.example.com", Port: 2222, Path: "/var/www"},
		{Name: "production", User: "web", Hostname: "example.com"},
		{Name: "six", User: "web", Hostname: "::1", Port: 2200, Environment: "production"},
		{Name: "bare", Hostname: "example.com"},
	}
	if len(f.Links) != len(want) {
		t.Fatalf("links = %+v", f.Links)
	}
	for i := range want {
		if f.Links[i] != want[i] {
			t.Errorf("link %d = %+v, want %+v", i, f.Links[i], want[i])
		}
	}
	if got := f.Links[2].Host(); got != "web@[::1]:2200" {
		t.Errorf("Host = %q", got)
	}
}

func TestLoadErrors(t *testing.T) {
	for text, want := range map[string]string{
		"[staging":                              "table name",
		"[staging]\npath = \"/x\"":              "host is missing",
		"[staging]\nhost = 3":                   "must be a string",
		"[staging]\nhost = \"a b\"":             "should look like",
		"[staging]\nhost = \"@x\"":              "should look like",
		"[staging]\nhost = \"a@x:ssh\"":         "should look like",
		"[staging]\nhost = \"a@x:99999\"":       "should look like",
		"[staging]\nhost = \"a\\u001b@x\"":      "control character",
		"[\"my server\"]\nhost = \"a@example\"": "not a valid link name",
	} {
		_, err := Load(write(t, t.TempDir(), text))
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), FileName) {
			t.Errorf("%q: error %v, want the file name and %q", text, err, want)
		}
	}
}

func TestMatch(t *testing.T) {
	hosts := []store.Host{
		{Name: "one", User: "web", Hostname: "Example.com", Port: 22, RemotePath: "/a/"},
		{Name: "two", User: "web", Hostname: "example.com", RemotePath: "/b"},
		{Name: "port", User: "web", Hostname: "example.com", Port: 2222},
		{Name: "root", User: "root", Hostname: "example.com"},
	}
	for _, tt := range []struct {
		link Link
		want string
	}{
		{Link{User: "web", Hostname: "example.com", Port: 2222, Path: "/elsewhere"}, "port"},
		{Link{User: "root", Hostname: "EXAMPLE.com", Port: 22}, "root"},
		{Link{User: "web", Hostname: "example.com", Path: "/a"}, "one"},
		{Link{User: "web", Hostname: "example.com", Path: "/b"}, "two"},
	} {
		if h, err := tt.link.Match(hosts); err != nil || h.Name != tt.want {
			t.Errorf("%+v matched %q, %v; want %q", tt.link, h.Name, err, tt.want)
		}
	}
	var none *NoHostError
	for _, l := range []Link{{User: "other", Hostname: "example.com"}, {Hostname: "example.com"}, {User: "web", Hostname: "example.com", Port: 23}} {
		if _, err := l.Match(hosts); !errors.As(err, &none) {
			t.Errorf("%+v: %v, want NoHostError", l, err)
		}
	}
	var many *AmbiguousError
	_, err := Link{User: "web", Hostname: "example.com", Path: "/c"}.Match(hosts)
	if !errors.As(err, &many) || !strings.Contains(err.Error(), "one (/a/), two (/b)") {
		t.Errorf("ambiguous: %v", err)
	}
}

func TestProduction(t *testing.T) {
	for _, tt := range []struct {
		name, linkEnv, hostEnv string
		want                   bool
	}{
		{"staging", "", "", false},
		{"staging", "", "staging", false},
		{"production", "", "", true},
		{"production-worker", "", "staging", true},
		{"worker_live", "", "", true},
		{"worker", "prod", "", true},
		{"reproduction", "", "", false},
		{"staging", "", "production", true},
		{"staging", "staging", "live", true},
		{"production", "staging", "", true},
	} {
		l := Link{Name: tt.name, Environment: tt.linkEnv}
		if got := l.Production(store.Host{Environment: tt.hostEnv}); got != tt.want {
			t.Errorf("%+v: %v", tt, got)
		}
	}
}

func TestSaveKeepsTheRest(t *testing.T) {
	p := write(t, t.TempDir(), `# our servers
owner = "ops"

[staging] # old box
host = "web@old.example.com"
# where the site is
path = "/old"
deploy = "main"

[production]
host = "web@example.com"
path = "/live"`)
	if err := Save(p, Link{Name: "staging", User: "web", Hostname: "new.example.com", Port: 2222, Environment: `a"b\c`}); err != nil {
		t.Fatal(err)
	}
	if err := Save(p, Link{Name: "worker", User: "web", Hostname: "w.example.com", Port: 22}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	want := `# our servers
owner = "ops"

[staging] # old box
host = "web@new.example.com:2222"
environment = "a\"b\\c"
# where the site is
deploy = "main"

[production]
host = "web@example.com"
path = "/live"

[worker]
host = "web@w.example.com"
`
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestSaveRefusesWhatItCantEdit(t *testing.T) {
	for _, text := range []string{
		`staging = {host = "web@old.example.com"}`,
		"[staging]\nhost = \"web@old.example.com\"\nnotes = \"\"\"\npath = here\n\"\"\"\n",
		"staging = 3\n",
	} {
		p := write(t, t.TempDir(), text)
		if err := Save(p, Link{Name: "staging", User: "web", Hostname: "new.example.com"}); err == nil {
			t.Errorf("%q: no error", text)
		}
		if got, _ := os.ReadFile(p); string(got) != text {
			t.Errorf("file changed to %q", got)
		}
	}
}
