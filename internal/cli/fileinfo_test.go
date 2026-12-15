package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFileStat(t *testing.T) {
	e := newEnv(t)
	p := e.write("site/config.php", "<?php return [];\n")
	mtime := time.Date(2026, 12, 1, 10, 30, 15, 123456789, time.UTC)
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}

	out := e.ok("file", "stat", p, "acme:"+p, e.path("site"), "--json")
	var res []statResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if len(res) != 3 {
		t.Fatalf("results = %+v", res)
	}
	if r := res[0]; r.Type != "file" || r.Size != 17 || r.Host != "" || !r.Modified.Equal(mtime) {
		t.Errorf("local stat = %+v", r)
	}
	if r := res[1]; r.Host != "acme" || r.Size != 17 || r.Modified.Unix() != mtime.Unix() {
		t.Errorf("remote stat = %+v", r)
	}
	if res[2].Type != "dir" {
		t.Errorf("dir stat = %+v", res[2])
	}

	if out := e.ok("file", "stat", "acme:"+p); !strings.Contains(out, "acme:"+p) || !strings.Contains(out, "17") {
		t.Errorf("stat text = %q", out)
	}
	e.fails("missing", "file", "stat", p, e.path("missing"))

	if err := os.Symlink(p, e.path("ln")); err == nil {
		out := e.ok("file", "stat", e.path("ln"), "--json")
		json.Unmarshal([]byte(out), &res)
		if res[0].Type != "link" || res[0].Link == "" || res[0].Size != 17 {
			t.Errorf("symlink stat = %+v", res[0])
		}
	}
}

func TestFileHash(t *testing.T) {
	e := newEnv(t)
	a := e.write("a.txt", "hello\n")
	b := e.write("remote/b.txt", "hello\n")
	c := e.write("remote/c.txt", "other\n")
	const helloSHA = "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"

	got := e.ok("file", "hash", a, "acme:"+b, "prod:"+c)
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 3 || lines[0] != helloSHA+"  "+a || lines[1] != helloSHA+"  acme:"+b ||
		strings.HasPrefix(lines[2], helloSHA) || !strings.HasSuffix(lines[2], "  prod:"+c) {
		t.Errorf("hash output:\n%s", got)
	}

	out := e.ok("file", "hash", a, "--algo", "md5", "--json")
	var res []hashResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Hash != "b1946ac92492d2347c6235b4d2611184" || res[0].Algo != "md5" || res[0].Size != 6 {
		t.Errorf("md5 = %+v", res)
	}

	e.fails("directory", "file", "hash", e.dir)
	e.fails("missing", "file", "hash", a, e.path("missing"))
	e.fails("unknown --algo", "file", "hash", a, "--algo", "crc")
}
