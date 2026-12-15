package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRemote records the ssh call and acts out the remote command.
type fakeRemote struct {
	args  []string
	stdin string
}

func (f *fakeRemote) run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	f.args = args
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		f.stdin = string(b)
	}
	remote := args[len(args)-1]
	switch {
	case strings.Contains(remote, "sleep"):
		<-ctx.Done()
		return -1, nil
	case strings.Contains(remote, "fail"):
		fmt.Fprint(stderr, "it broke\n")
		return 3, nil
	case strings.Contains(remote, "big"):
		fmt.Fprint(stdout, strings.Repeat("x", maxExecOutput+10))
		return 0, nil
	case strings.Contains(args[len(args)-2], "down"):
		fmt.Fprint(stderr, "ssh: connect to host down.test port 22: Connection refused\n")
		return exitSSH, nil
	}
	fmt.Fprint(stdout, "ok\n")
	return 0, nil
}

func newExecEnv(t *testing.T) (*env, *fakeRemote) {
	e := newEnv(t)
	f := &fakeRemote{}
	e.execRun = f.run
	return e, f
}

func TestExecArgs(t *testing.T) {
	e, f := newExecEnv(t)
	if got := e.ok("exec", "acme", "--", "git", "status", "--short"); got != "ok\n" {
		t.Errorf("output = %q", got)
	}
	remote := f.args[len(f.args)-1]
	if f.args[len(f.args)-2] != "web@acme.test" || !strings.HasPrefix(remote, "bash -lc ") {
		t.Errorf("args = %q", f.args)
	}
	// starts in the remote path, the words are joined like ssh does
	if !strings.Contains(remote, "cd /var/www || exit 1\ngit status --short'") {
		t.Errorf("remote = %q", remote)
	}
	// flags after the host belong to the command, no "--" needed
	e.ok("exec", "acme", "ls", "-la")
	if remote := f.args[len(f.args)-1]; !strings.Contains(remote, "\nls -la'") {
		t.Errorf("remote without -- = %q", remote)
	}
	e.ok("exec", "--cwd", "/tmp", "acme", "pwd")
	if remote := f.args[len(f.args)-1]; !strings.Contains(remote, "cd /tmp ||") || strings.Contains(remote, "/var/www") {
		t.Errorf("--cwd remote = %q", remote)
	}
	// stdin is passed on
	if _, _, err := e.runIn("<?php echo 1;", "exec", "acme", "--", "php"); err != nil || f.stdin != "<?php echo 1;" {
		t.Errorf("stdin = %q %v", f.stdin, err)
	}
	e.fails("give a host and a command", "exec", "acme")
	e.fails("the command is empty", "exec", "acme", "--")
	e.fails("no host matches", "exec", "nowhere", "ls")
	e.fails("ambiguous", "exec", "pro", "ls")
}

func TestExecProductionGuard(t *testing.T) {
	e, f := newExecEnv(t)
	e.fails("--allow-production", "exec", "prod", "--", "ls")
	if f.args != nil {
		t.Fatal("ran on a production host without the flag")
	}
	e.ok("exec", "--allow-production", "prod", "--", "ls")
	if f.args == nil {
		t.Error("--allow-production did not run the command")
	}
}

func TestExecExitStatus(t *testing.T) {
	e, _ := newExecEnv(t)
	out, stderr, err := e.runIn("", "exec", "acme", "fail")
	if ExitCode(err) != 3 || !silent(err) || out != "" || stderr != "it broke\n" {
		t.Errorf("failing command: %q %q %v", out, stderr, err)
	}

	e.ok("add", "down", "web@down.test", "--no-check")
	_, stderr, err = e.runIn("", "exec", "down", "ls")
	if ExitCode(err) != exitSSH || !strings.Contains(stderr, "Connection refused") {
		t.Errorf("ssh failure: %q %v", stderr, err)
	}

	start := time.Now()
	_, stderr, err = e.runIn("", "exec", "--timeout", "50ms", "acme", "sleep", "10")
	if ExitCode(err) != exitTimeout || !strings.Contains(stderr, "--timeout") || time.Since(start) > 5*time.Second {
		t.Errorf("timeout: %q %v", stderr, err)
	}
}

func TestExecJSON(t *testing.T) {
	e, _ := newExecEnv(t)
	var res execResult
	out, _, err := e.runIn("", "exec", "--json", "acme", "fail")
	if ExitCode(err) != 3 {
		t.Errorf("exit = %v", err)
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if res.Host != "acme" || res.ExitCode != 3 || res.Stderr != "it broke\n" || res.Stdout != "" || res.Dir != "/var/www" || res.TimedOut {
		t.Errorf("json = %+v", res)
	}

	out = e.ok("exec", "--json", "acme", "big")
	res = execResult{}
	json.Unmarshal([]byte(out), &res)
	if !res.Truncated || len(res.Stdout) != maxExecOutput {
		t.Errorf("big output: truncated=%v len=%d", res.Truncated, len(res.Stdout))
	}

	out, _, _ = e.runIn("", "exec", "--json", "--timeout", "20ms", "acme", "sleep")
	res = execResult{}
	json.Unmarshal([]byte(out), &res)
	if !res.TimedOut || res.ExitCode != exitTimeout {
		t.Errorf("timeout json = %+v", res)
	}
}

// manyEnv has three web hosts tagged "web" (web3 is production) and a
// fake ssh that fails on hosts with "bad" in the name.
func manyEnv(t *testing.T) (*env, *[]string, *sync.Mutex) {
	e := newEnv(t)
	for _, h := range []string{"web1", "web2", "bad3"} {
		e.ok("add", h, "u@"+h+".test", "--no-check", "-t", "web")
	}
	e.ok("add", "web4", "u@web4.test", "--no-check", "-t", "web", "-e", "production")
	var mu sync.Mutex
	var ran []string
	e.execRun = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		target := args[len(args)-2]
		b, _ := io.ReadAll(stdin)
		mu.Lock()
		ran = append(ran, target)
		mu.Unlock()
		if strings.Contains(args[len(args)-1], "sleep") {
			select {
			case <-ctx.Done():
				return -1, nil
			case <-time.After(50 * time.Millisecond):
			}
		}
		if strings.Contains(target, "bad") {
			fmt.Fprintln(stderr, "boom on", target)
			return 2, nil
		}
		fmt.Fprintf(stdout, "hello from %s %s\n", target, b)
		return 0, nil
	}
	return e, &ran, &mu
}

func TestExecManySelection(t *testing.T) {
	e, ran, _ := manyEnv(t)

	out, _, err := e.runIn("", "exec", "--tag", "web", "--", "uptime")
	if ExitCode(err) != 1 {
		t.Errorf("exit = %v", err)
	}
	if strings.Join(*ran, ",") != "u@bad3.test,u@web1.test,u@web2.test" {
		t.Errorf("ran = %v", *ran)
	}
	for _, want := range []string{"==> web1 (u@web1.test) <==", "hello from u@web1.test", "boom on u@bad3.test", "NAME  STATUS", "web4  skipped", "production host"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	*ran = nil
	e.ok("exec", "web1,web2", "--", "uptime")
	if strings.Join(*ran, ",") != "u@web1.test,u@web2.test" {
		t.Errorf("list ran = %v", *ran)
	}

	*ran = nil
	e.run("exec", "--all", "web", "uptime") // web4 is production and skipped
	if got := strings.Join(*ran, ","); !strings.Contains(got, "u@web1.test") || !strings.Contains(got, "u@web2.test") || strings.Contains(got, "web4") {
		t.Errorf("--all ran = %v", *ran)
	}
	e.fails("ambiguous", "exec", "web", "uptime") // without --all a query is one host
	e.fails("no host has the tag", "exec", "--tag", "nope", "--", "ls")
	e.fails("need several hosts", "exec", "--parallel", "2", "acme", "ls")
	e.fails("between 1 and", "exec", "--parallel", "20", "--tag", "web", "ls")
	e.fails("every selected host is a production host", "exec", "web4,prod", "ls")

	*ran = nil
	e.ok("exec", "--allow-production", "web1,web4", "uptime")
	if len(*ran) != 2 {
		t.Errorf("--allow-production ran = %v", *ran)
	}

	// stdin goes to every host
	out, _, _ = e.runIn("data", "exec", "web1,web2", "cat")
	if strings.Count(out, "test data") != 2 {
		t.Errorf("stdin not shared:\n%s", out)
	}
}

func TestExecManyFailFastAndParallel(t *testing.T) {
	e, ran, _ := manyEnv(t)
	out, _, err := e.runIn("", "exec", "--fail-fast", "bad3,web1,web2", "uptime")
	if ExitCode(err) != 1 || len(*ran) != 1 {
		t.Errorf("fail-fast ran %v (%v)", *ran, err)
	}
	if !strings.Contains(out, "not run") || !strings.Contains(out, "--fail-fast") {
		t.Errorf("fail-fast summary:\n%s", out)
	}

	*ran = nil
	start := time.Now()
	out = e.ok("exec", "--parallel", "3", "web1,web2,acme", "sleep")
	if len(*ran) != 3 || time.Since(start) > 140*time.Millisecond {
		t.Errorf("parallel ran %v in %s", *ran, time.Since(start))
	}
	// each host's output stays together under its header
	for _, h := range []string{"web1", "web2"} {
		if !strings.Contains(out, "==> "+h+" (u@"+h+".test) <==\nhello from u@"+h+".test") {
			t.Errorf("%s block mixed up:\n%s", h, out)
		}
	}
}

func TestExecManyJSON(t *testing.T) {
	e, _, _ := manyEnv(t)
	out, _, err := e.runIn("", "exec", "--json", "--tag", "web", "--", "uptime")
	if ExitCode(err) != 1 {
		t.Errorf("exit = %v", err)
	}
	var res []manyResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	status := map[string]manyResult{}
	for _, r := range res {
		status[r.Host] = r
	}
	if len(res) != 4 || status["web1"].Status != "ok" || status["bad3"].Status != "failed" || status["bad3"].ExitCode != 2 ||
		status["web4"].Status != "skipped" || status["web1"].Stdout != "hello from u@web1.test \n" || status["bad3"].Stderr == "" {
		t.Errorf("json = %s", out)
	}
}
