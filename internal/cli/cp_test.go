package cli

import (
	"os"
	"runtime"
	"testing"
)

// A refusal comes before haven connects, whatever the other flags say.
func TestCopyProductionRefused(t *testing.T) {
	e, _, _ := aliasEnv(t)
	t.Chdir(e.path("site"))
	src := e.write("site/a.txt", "new")
	for _, args := range [][]string{
		{src, "prod:/srv/"},
		{"--overwrite", src, "prod:/srv/"},
		{"--skip", src, "prod:/srv/"},
		{"--newer", src, "prod:/srv/"},
		{"--rename", src, "prod:/srv/"},
		{"acme:/a.txt", "prod:/srv/"},
		{"prod:/a.txt", "prod:/srv/"},   // looked up as a source first
		{src, "@production:"},           // only .haven says so
		{src, "@sneaky-staging:/srv/"},  // only the host list says so
		{"acme:/a.txt", "@production:"}, // one host, two names
	} {
		e.fails("--allow-production", append([]string{"cp"}, args...)...)
	}
	if len(e.dialed) != 0 {
		t.Errorf("connected to %v", e.dialed)
	}
}

func TestCopyProductionAllowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the in-process SFTP server needs POSIX paths")
	}
	e := newEnv(t)
	src := e.write("a.txt", "hi")
	dir := e.path("remote")

	e.fails("--allow-production", "cp", src, "prod:"+dir+"/new/")
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("a refused copy created the directory")
	}
	e.ok("cp", "--allow-production", src, "prod:"+dir+"/new/")
	if got := e.read("remote/new/a.txt"); got != "hi" {
		t.Errorf("content = %q", got)
	}

	// Copying from production never needs the flag.
	e.ok("cp", "prod:"+dir+"/new/a.txt", e.path("local.txt"))
	e.ok("cp", "prod:"+dir+"/new/a.txt", "acme:"+dir+"/staging.txt")
	if e.read("local.txt") != "hi" || e.read("remote/staging.txt") != "hi" {
		t.Error("copy from production failed")
	}
}
