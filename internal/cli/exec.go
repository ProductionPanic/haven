package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ProductionPanic/haven/v2/internal/sshx"
	"github.com/ProductionPanic/haven/v2/internal/store"
	"github.com/ProductionPanic/haven/v2/internal/tui/theme"
)

const (
	// maxExecOutput caps stdout and stderr each in --json output.
	maxExecOutput = 1 << 20
	// exitTimeout is the status for a command stopped by --timeout, like timeout(1).
	exitTimeout = 124
	// exitSSH is ssh's own status when it can't connect or log in.
	exitSSH = 255
)

// execRunner runs ssh with args and returns the remote command's exit
// status. An error means ssh could not be started at all.
type execRunner func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)

// runSSH runs the system ssh binary.
func runSSH(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	// Don't hang on a stdin that is never closed once ssh has exited.
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
		return exitErr.ExitCode(), nil
	case ctx.Err() != nil:
		return -1, nil // killed by the timeout
	}
	return 0, err
}

// cappedBuffer keeps the first max bytes written to it.
type cappedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); len(p) > room {
		b.buf.Write(p[:max(room, 0)])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

type execResult struct {
	Host       string `json:"host"`
	Dir        string `json:"dir,omitempty"`
	Command    string `json:"command"`
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	Truncated  bool   `json:"truncated"` // stdout or stderr was cut at 1 MiB
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
}

// execOptions are the flags shared by single- and multi-host exec.
type execOptions struct {
	asJSON, allowProd, all, failFast bool
	dir                              string
	dirSet                           bool
	tag                              string
	parallel                         int
	timeout                          time.Duration
}

// runOne runs command on h, writing the command's output to stdout and
// stderr. ExitCode is set on the result; an error means ssh didn't start.
func (a *app) runOne(ctx context.Context, h store.Host, command string, o execOptions, stdin io.Reader, stdout, stderr io.Writer) (execResult, error) {
	dir := h.RemotePath
	if o.dirSet {
		dir = o.dir
	}
	res := execResult{Host: h.Name, Dir: dir, Command: command}
	sshArgs, err := sshx.RunArgs(a.withPolicy(h), dir, command)
	if err != nil {
		return res, err
	}
	_ = a.store.MarkUsed(ctx, h.ID)
	if o.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}
	run := a.execRun
	if run == nil {
		run = runSSH
	}
	start := time.Now()
	code, err := run(ctx, sshArgs, stdin, stdout, stderr)
	res.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		return res, fmt.Errorf("ssh: %w", err)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut, code = true, exitTimeout
	}
	res.ExitCode = code
	return res, nil
}

// commandWords drops the "--" cobra keeps when flag parsing already
// stopped at the host.
func commandWords(words []string) string {
	if len(words) > 0 && words[0] == "--" {
		words = words[1:]
	}
	return strings.Join(words, " ")
}

func (a *app) execCmd() *cobra.Command {
	var o execOptions
	cmd := &cobra.Command{
		Use:   "exec [flags] <host> [--] <command>...",
		Short: "Run a command on one host or several (production needs --allow-production)",
		Long: `Run a shell command on a host over ssh, without a terminal, and exit with
its exit status. The words of the command are joined with spaces and run by
bash, like ssh does, so quote them as you would for ssh.

It runs in a bash login shell (bash -lc) that also loads nvm when
~/.nvm/nvm.sh (or $NVM_DIR/nvm.sh) exists, so node and npm work. It starts
in the host's remote path, or the login directory without one; --cwd
picks another directory. Stdin is passed on, so a script can be piped in.

A command can change anything, so on a production host exec is refused
unless you pass --allow-production. haven's flags go before the host.

Exit status: the command's own; 124 when --timeout stopped it; 255 when
ssh could not connect or log in.

--timeout and ctrl-c stop haven's ssh. Without a terminal the server gets
no hangup, so a command that is already running there may carry on until
it finishes by itself.

Several hosts: pick them with --tag (no host argument then), a comma
separated list of names (a,b,c), or --all for every host a query matches.
They run one after another unless --parallel says otherwise (at most 8);
--fail-fast starts no new host after a failure, and ctrl-c stops cleanly.
Production hosts are skipped (and reported) without --allow-production.
Each host's output (stdout and stderr) gets a header, and a table at the
end shows the status of every host. Exit status 1 when any host failed,
130 after ctrl-c.`,
		Example: `  haven exec acme -- git status --short
  haven exec acme -- php artisan about --only=environment
  haven exec acme --cwd /tmp -- 'ls -la | head'
  haven exec --json --timeout 2m acme -- npm ci
  haven exec acme -- php < import.php
  haven exec @staging -- wp plugin list     # this project's server, see "haven link"
  haven exec --tag node --fail-fast -- 'nvm install 24 && node -v'
  haven exec --parallel 4 web1,web2,web3 -- uptime
  haven exec --all --json staging -- 'git -C ~/site log -1 --format=%h'`,
		Args: func(cmd *cobra.Command, args []string) error {
			if o.tag != "" {
				if len(args) < 1 {
					return errors.New("give a command: haven exec --tag <tag> -- <command>")
				}
				return nil
			}
			if len(args) < 2 {
				return errors.New("give a host and a command: haven exec <host> -- <command>")
			}
			return nil
		},
		ValidArgsFunction: a.completeExecHost,
		SilenceErrors:     true, // the command's exit status is reported quietly
		RunE: func(cmd *cobra.Command, args []string) error {
			o.dirSet = cmd.Flags().Changed("cwd")
			switch {
			case o.timeout < 0:
				return errors.New("--timeout must not be negative")
			case o.parallel < 1 || o.parallel > maxParallel:
				return fmt.Errorf("--parallel must be between 1 and %d", maxParallel)
			}
			if o.tag != "" || o.all || strings.Contains(args[0], ",") {
				return a.execMany(cmd, args, o)
			}
			if o.parallel != 1 || o.failFast {
				return errors.New("--parallel and --fail-fast need several hosts: use --tag, a,b,c or --all")
			}

			h, err := a.resolveStrict(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if theme.IsProduction(h.Environment) && !o.allowProd {
				return fmt.Errorf("%s is a production host; pass --allow-production to run commands there, but only when the user asked for it", h.Name)
			}
			command := commandWords(args[1:])
			if strings.TrimSpace(command) == "" {
				return errors.New("the command is empty")
			}
			var stdin io.Reader = cmd.InOrStdin()
			if f, ok := stdin.(*os.File); ok && isTerminal(f) {
				stdin = nil // nothing piped in: don't wait on the keyboard
			}

			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			var outBuf, errBuf *cappedBuffer
			if o.asJSON {
				outBuf, errBuf = &cappedBuffer{max: maxExecOutput}, &cappedBuffer{max: maxExecOutput}
				stdout, stderr = outBuf, errBuf
			}
			res, err := a.runOne(cmd.Context(), h, command, o, stdin, stdout, stderr)
			if err != nil {
				return err
			}
			if o.asJSON {
				res.Stdout, res.Stderr = outBuf.buf.String(), errBuf.buf.String()
				res.Truncated = outBuf.truncated || errBuf.truncated
				if err := printJSON(cmd.OutOrStdout(), res); err != nil {
					return err
				}
			} else if res.TimedOut {
				fmt.Fprintf(cmd.ErrOrStderr(), "haven: %s: stopped after --timeout %s\n", h.Name, o.timeout)
			}
			if res.ExitCode != 0 {
				return &exitError{code: res.ExitCode}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false) // everything after the host belongs to the command
	f.StringVar(&o.dir, "cwd", "", "directory to run in (default: the host's remote path, else the login directory)")
	f.DurationVar(&o.timeout, "timeout", 0, "stop the command after this long, per host, e.g. 30s or 5m (default: no limit)")
	f.BoolVar(&o.allowProd, "allow-production", false, "allow running on production hosts")
	f.BoolVar(&o.asJSON, "json", false, "output JSON (exit_code, stdout, stderr, duration_ms, timed_out)")
	f.StringVarP(&o.tag, "tag", "t", "", "run on every host with this tag (no host argument)")
	f.BoolVar(&o.all, "all", false, "run on every host the query matches, not just one")
	f.IntVar(&o.parallel, "parallel", 1, "with several hosts: how many run at the same time (1-8)")
	f.BoolVar(&o.failFast, "fail-fast", false, "with several hosts: start no new host after one fails")
	a.addAcceptNew(f)
	cmd.RegisterFlagCompletionFunc("tag", a.completeTags)
	return cmd
}

// completeExecHost completes only the host; the command is the user's.
func (a *app) completeExecHost(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveDefault
	}
	return a.completeTargets(cmd, args, toComplete)
}
