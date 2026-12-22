package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ProductionPanic/haven/v2/internal/store"
)

// aliasEnv is a project on two hosts. "remote" stands for the servers' disk.
func aliasEnv(t *testing.T) (*env, *fakeRemote, string) {
	t.Helper()
	e := projectEnv(t)
	f := &fakeRemote{}
	e.execRun = f.run
	live := e.path("remote/live")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	e.write("site/.haven", `[staging]
host = "web@acme.test"
path = "`+filepath.ToSlash(live)+`"
[own-path]
host = "web@acme.test"
[production]
host = "web@acme.test"
path = "/srv/live"
[sneaky-staging]
host = "web@prod.test"
[gone]
host = "web@gone.test"
`)
	return e, f, live
}

func TestAliasGetAndErrors(t *testing.T) {
	e, _, live := aliasEnv(t)
	t.Chdir(e.path("site/theme")) // works from a subdirectory
	if got := e.ok("get", "@staging"); got != "web@acme.test" {
		t.Errorf("get = %q", got)
	}
	for link, want := range map[string]string{
		"@staging":        filepath.ToSlash(live) + " ",
		"@own-path":       "/var/www ",
		"@production":     "/srv/live production",
		"@sneaky-staging": " production",
	} {
		if got := strings.TrimSuffix(e.ok("get", link, "--format", "{{.RemotePath}} {{.Environment}}"), "\n"); got != want {
			t.Errorf("get %s = %q, want %q", link, got, want)
		}
	}

	// "acme" and "prod" exist as hosts, but an alias is never a search.
	for _, args := range [][]string{{"get", "@acme"}, {"ssh", "@acme"}, {"@acme"}, {"exec", "@acme", "ls"}, {"file", "read", "@acme:x"}, {"cp", "@acme:x", "."}} {
		e.fails("no link @acme in", args...)
	}
	e.fails("it has @staging, @own-path, @production", "get", "@stag")
	e.fails("haven add gone.test web@gone.test", "ssh", "@gone")
	for _, args := range [][]string{
		{"edit", "@staging", "--port", "1", "--no-check"}, {"rm", "@staging", "--yes"}, {"check", "@staging"},
		{"trust", "@staging"}, {"servers", "@staging"}, {"link", "other", "@staging"},
	} {
		e.fails("@names only work with", args...)
	}
	e.fails("--all takes a search", "exec", "--all", "@staging", "ls")

	t.Chdir(e.dir) // outside the project
	e.fails("no .haven file", "get", "@staging")
	e.fails("no .haven file", "@staging")
	if len(e.dialed) != 0 {
		t.Errorf("connected to %v", e.dialed)
	}
	// Nothing about the link ended up in the database.
	if got := e.ok("get", "acme", "--format", "{{.RemotePath}}|{{.Environment}}"); got != "/var/www|\n" {
		t.Errorf("host changed: %q", got)
	}
}

func TestAliasExec(t *testing.T) {
	e, f, _ := aliasEnv(t)
	remote := func() string { return f.args[len(f.args)-1] }

	e.ok("exec", "@own-path", "--", "pwd")
	if !strings.Contains(remote(), "cd /var/www ||") {
		t.Errorf("own-path: %q", remote())
	}
	f.args = nil
	e.fails("--allow-production", "exec", "@production", "--", "pwd") // only .haven says so
	e.fails("--allow-production", "exec", "@sneaky-staging", "--", "pwd")
	if f.args != nil {
		t.Fatal("ran on production without the flag")
	}
	e.ok("exec", "--allow-production", "@production", "--", "pwd")
	if !strings.Contains(remote(), "cd /srv/live ||") {
		t.Errorf("production: %q", remote())
	}
	e.ok("exec", "--cwd", "/tmp", "@own-path", "--", "pwd")
	if !strings.Contains(remote(), "cd /tmp ||") || strings.Contains(remote(), "/var/www") {
		t.Errorf("--cwd: %q", remote())
	}
}

func TestAliasExecMany(t *testing.T) {
	e, _, _ := aliasEnv(t)
	hosts := func(list string) []store.Host {
		t.Helper()
		a := &app{dbPath: e.db}
		defer a.close()
		if err := a.open(); err != nil {
			t.Fatal(err)
		}
		hs, _, err := a.selectHosts(t.Context(), []string{list, "ls"}, execOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return hs
	}
	// Two links on one host are two places to run.
	if hs := hosts("@staging,@production"); len(hs) != 2 {
		t.Errorf("hosts = %+v", hs)
	}
	if hs := hosts("acme,@own-path"); len(hs) != 1 {
		t.Errorf("the same place twice: %+v", hs)
	}
	// The same place under two names: production wins, in either order.
	e.write("site/.haven", "[production]\nhost = \"web@acme.test\"\n")
	for _, list := range []string{"acme,@production", "@production,acme"} {
		if hs := hosts(list); len(hs) != 1 || hs[0].Environment != "production" {
			t.Errorf("%s = %+v", list, hs)
		}
	}
	e.fails("every selected host is a production host", "exec", "acme,@production", "ls")
}

func TestAliasFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the in-process SFTP server needs POSIX paths")
	}
	e, _, live := aliasEnv(t)
	e.ok("file", "create", "@staging:a.txt", "--content", "hi\n")
	if got := e.read("remote/live/a.txt"); got != "hi\n" {
		t.Errorf("content = %q", got)
	}
	if got := e.ok("file", "read", "@staging:sub/../a.txt"); got != "hi\n" {
		t.Errorf("relative = %q", got)
	}
	if got := e.ok("file", "read", "@staging:"+live+"/a.txt"); got != "hi\n" {
		t.Errorf("absolute = %q", got)
	}
	if got := e.ok("file", "list", "@staging:"); !strings.Contains(got, "a.txt") {
		t.Errorf("list = %q", got)
	}
	e.ok("cp", "@staging:a.txt", "b.txt")
	e.ok("cp", "b.txt", "@staging:")
	if e.read("site/b.txt") != "hi\n" || e.read("remote/live/b.txt") != "hi\n" {
		t.Error("cp did not use the project directory")
	}
	// A plain host name and ~ still start in the login directory.
	e.fails("does not exist", "file", "read", "acme:a.txt")
	e.fails("does not exist", "file", "read", "@staging:~/a.txt")

	e.fails("refusing to delete the project directory", "file", "delete", "--recursive", "@staging:")
	e.fails("refusing to delete the project directory", "file", "delete", "--recursive", "@staging:sub/..")
	e.ok("file", "delete", "@staging:a.txt")

	for _, args := range [][]string{
		{"create", "@production:x", "--content", "x"},
		{"modify", "@production:x", "--append", "--content", "x"},
		{"delete", "@production:x"},
	} {
		e.fails("--allow-production", append([]string{"file"}, args...)...)
	}
}

func TestAliasCompletion(t *testing.T) {
	e, _, _ := aliasEnv(t)
	t.Setenv("HAVEN_DB", e.db) // __complete doesn't see --db
	for _, tt := range []struct{ want, not, cmd, word string }{
		{"@staging\t", "@production", "ssh", "@s"},
		{"@staging\t", "", "get", ""},
		{"@own-path\t", "", "exec", "@"},
		{"@staging:", "@production", "cp", "@st"},
		{"acme\t", "@staging", "edit", ""},
	} {
		out := e.ok("__complete", tt.cmd, tt.word)
		if !strings.Contains(out, tt.want) || tt.not != "" && strings.Contains(out, tt.not) {
			t.Errorf("%s %q: %q", tt.cmd, tt.word, out)
		}
	}
	if out := e.ok("__complete", "file", "read", "@st"); !strings.Contains(out, "@staging:") {
		t.Errorf("file read: %q", out)
	}
}
