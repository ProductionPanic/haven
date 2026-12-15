package cli

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func (e *env) write(name, content string) string {
	e.t.Helper()
	p := e.path(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func gz(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}

// numbered returns lines "line 1\n" … "line n\n".
func numbered(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestFileTail(t *testing.T) {
	e := newEnv(t)
	small := e.write("small.log", "a\nb\nc\n")
	if got := e.ok("file", "tail", small, "-n", "2"); got != "b\nc\n" {
		t.Errorf("tail small = %q", got)
	}
	if got := e.ok("file", "tail", small); got != "a\nb\nc\n" {
		t.Errorf("tail more lines than the file = %q", got)
	}
	if got := e.ok("file", "tail", e.write("nonl.log", "a\nb\nc"), "-n", "2"); got != "b\nc" {
		t.Errorf("tail without final newline = %q", got)
	}
	if got := e.ok("file", "tail", e.write("empty.log", "")); got != "" {
		t.Errorf("tail empty = %q", got)
	}

	// several chunks: the last lines come from the end only
	big := e.write("big.log", numbered(50000))
	if got := e.ok("file", "tail", big, "-n", "3"); got != "line 49998\nline 49999\nline 50000\n" {
		t.Errorf("tail big = %q", got)
	}
	out, stderr, err := e.runIn("", "file", "tail", big, "-n", "10000", "--max-bytes", "100")
	if err != nil || !strings.HasSuffix(out, "line 50000\n") || len(out) > 100 || !strings.Contains(stderr, "--max-bytes") {
		t.Errorf("tail over --max-bytes: %q %q %v", out, stderr, err)
	}

	z := e.write("old.log.gz", gz(t, numbered(1000)))
	out = e.ok("file", "tail", z, "-n", "2", "--json")
	var res tailResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if !res.Compressed || res.Lines != 2 || res.Content != "line 999\nline 1000\n" || res.Truncated {
		t.Errorf("tail gz = %+v", res)
	}

	e.fails("binary", "file", "tail", e.write("bin", "a\x00b\n"))
	e.fails("directory", "file", "tail", e.dir)
	e.fails("positive", "file", "tail", small, "-n", "0")
}

func TestFileReadGzip(t *testing.T) {
	e := newEnv(t)
	z := e.write("a.log.gz", gz(t, "one\ntwo\n"))
	if got := e.ok("file", "read", z); got != "one\ntwo\n" {
		t.Errorf("read gz = %q", got)
	}
}

func TestFileGrep(t *testing.T) {
	e := newEnv(t)
	log := e.write("app.log", "INFO start\nERROR boom\ninfo ok\nERROR again\nINFO end\n")

	if got := e.ok("file", "grep", log, "ERROR"); got != "2:ERROR boom\n4:ERROR again\n" {
		t.Errorf("grep = %q", got)
	}
	if got := e.ok("file", "grep", log, "info", "-i"); got != "1:INFO start\n3:info ok\n5:INFO end\n" {
		t.Errorf("grep -i = %q", got)
	}
	// plain text is literal; -E is a regexp
	if _, err := e.run("file", "grep", log, "ERR.R"); ExitCode(err) != 1 {
		t.Errorf("literal pattern matched as regexp: %v", err)
	}
	if got := e.ok("file", "grep", log, "-E", "^ERR.R a"); got != "4:ERROR again\n" {
		t.Errorf("grep -E = %q", got)
	}
	if got := e.ok("file", "grep", log, "ERROR", "--max", "1"); got != "2:ERROR boom\n" {
		t.Errorf("grep --max = %q", got)
	}
	got := e.ok("file", "grep", log, "ERROR", "-C", "1")
	want := "1-INFO start\n2:ERROR boom\n3-info ok\n4:ERROR again\n5-INFO end\n"
	if got != want {
		t.Errorf("grep -C 1 = %q, want %q", got, want)
	}
	ctx := e.write("ctx.log", numbered(20))
	got = e.ok("file", "grep", ctx, "-E", "^line (3|10)$", "-C", "1")
	want = "2-line 2\n3:line 3\n4-line 4\n--\n9-line 9\n10:line 10\n11-line 11\n"
	if got != want {
		t.Errorf("grep groups = %q, want %q", got, want)
	}

	out := e.ok("file", "grep", log, "boom", "-C", "1", "--json")
	var res grepResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Line != 2 || res.Files != 1 ||
		strings.Join(res.Matches[0].Before, "|") != "INFO start" || strings.Join(res.Matches[0].After, "|") != "info ok" {
		t.Errorf("grep --json = %+v", res)
	}

	// exit status: 1 without matches (and silent), 2 on errors
	out, stderr, err := e.runIn("", "file", "grep", log, "nothing")
	if ExitCode(err) != 1 || !silent(err) || out != "" || stderr != "" {
		t.Errorf("no match: %q %q %v", out, stderr, err)
	}
	if _, err := e.run("file", "grep", e.path("missing.log"), "x"); ExitCode(err) != 2 {
		t.Errorf("missing file exit = %d", ExitCode(err))
	}
	if _, err := e.run("file", "grep", log, "-E", "("); ExitCode(err) != 2 || !strings.Contains(err.Error(), "regular expression") {
		t.Errorf("bad regexp: %v", err)
	}
	if _, err := e.run("file", "grep", e.write("bin", "ERROR\x00"), "ERROR"); ExitCode(err) != 2 {
		t.Errorf("binary file exit = %d", ExitCode(err))
	}

	// very long lines are matched in full and cut in the output
	long := strings.Repeat("x", maxGrepLine+100) + "NEEDLE\n"
	got = e.ok("file", "grep", e.write("long.log", long), "NEEDLE")
	if !strings.HasSuffix(got, "…\n") || len(got) > maxGrepLine+20 {
		t.Errorf("long line: %d bytes", len(got))
	}
}

func TestFileGrepManyFiles(t *testing.T) {
	e := newEnv(t)
	e.write("logs/access.log", "GET /wp-login.php\nGET /\n")
	e.write("logs/access.log.1", "GET /about\n")
	e.write("logs/access.log.2.gz", gz(t, "GET /wp-login.php?x\n"))
	e.write("logs/sub/error.log", "wp-login failed\n")
	e.write("logs/img.png", "\x89PNG\x00wp-login")

	dir := e.path("logs")
	got := e.ok("file", "grep", dir, "wp-login")
	want := strings.Join([]string{
		filepath.Join(dir, "access.log") + ":1:GET /wp-login.php",
		filepath.Join(dir, "access.log.2.gz") + ":1:GET /wp-login.php?x",
		filepath.Join(dir, "sub", "error.log") + ":1:wp-login failed",
	}, "\n") + "\n"
	if got != want {
		t.Errorf("grep dir = %q, want %q", got, want)
	}
	out := e.ok("file", "grep", dir, "wp-login", "--json")
	var res grepResult
	json.Unmarshal([]byte(out), &res)
	if res.Files != 4 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "img.png") {
		t.Errorf("files %d, skipped %v", res.Files, res.Skipped)
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		locked := e.path("logs/locked")
		os.Mkdir(locked, 0o000)
		defer os.Chmod(locked, 0o755)
		out := e.ok("file", "grep", dir, "wp-login", "--json")
		var res grepResult
		json.Unmarshal([]byte(out), &res)
		if len(res.Matches) != 3 || !strings.Contains(strings.Join(res.Skipped, "|"), "locked/") {
			t.Errorf("unreadable subdirectory: %d matches, skipped %v", len(res.Matches), res.Skipped)
		}
	}

	glob := filepath.Join(dir, "access.log*")
	got = e.ok("file", "grep", glob, "GET")
	if strings.Count(got, "\n") != 4 || strings.Contains(got, "error.log") {
		t.Errorf("grep glob = %q", got)
	}
	e.fails("no files match", "file", "grep", filepath.Join(dir, "*.txt"), "x")

	_, stderr, err := e.runIn("", "file", "grep", dir, "GET", "--max", "2")
	if err != nil || !strings.Contains(stderr, "stopped after 2 matches") {
		t.Errorf("--max over files: %q %v", stderr, err)
	}
}

func TestFileSearchOnHost(t *testing.T) {
	e := newEnv(t)
	log := e.write("remote/laravel.log", numbered(30000))
	// reading production hosts never needs --allow-production
	if got := e.ok("file", "tail", "prod:"+log, "-n", "1"); got != "line 30000\n" {
		t.Errorf("remote tail = %q", got)
	}
	if got := e.ok("file", "grep", "prod:"+log, "-E", "^line 2999[89]$"); got != "29998:line 29998\n29999:line 29999\n" {
		t.Errorf("remote grep = %q", got)
	}
	e.write("remote/old.log.gz", gz(t, "boom\n"))
	if got := e.ok("file", "grep", "acme:"+e.path("remote/*.gz"), "boom"); !strings.HasSuffix(got, "old.log.gz:1:boom\n") {
		t.Errorf("remote glob gz = %q", got)
	}
	if got := e.ok("file", "tail", "acme:"+e.path("remote/old.log.gz")); got != "boom\n" {
		t.Errorf("remote tail gz = %q", got)
	}
}
