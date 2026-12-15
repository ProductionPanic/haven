package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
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
