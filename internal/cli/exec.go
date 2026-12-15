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

func (a *app) execCmd() *cobra.Command {
	var asJSON, allowProd bool
	var dir string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "exec [flags] <host> [--] <command>...",
		Short: "Run a command on a host (production needs --allow-production)",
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
ssh could not connect or log in.`,
		Example: `  haven exec acme -- git status --short
  haven exec acme -- php artisan about --only=environment
  haven exec acme --cwd /tmp -- 'ls -la | head'
  haven exec --json --timeout 2m acme -- npm ci
  haven exec acme -- php < import.php`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 2 {
				return errors.New("give a host and a command: haven exec <host> -- <command>")
			}
			return nil
		},
		ValidArgsFunction: a.completeExecHost,
		SilenceErrors:     true, // the command's exit status is reported quietly
		RunE: func(cmd *cobra.Command, args []string) error {
			if timeout < 0 {
				return errors.New("--timeout must not be negative")
			}
			h, err := a.resolveStrict(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if theme.IsProduction(h.Environment) && !allowProd {
				return fmt.Errorf("%s is a production host; pass --allow-production to run commands there, but only when the user asked for it", h.Name)
			}
			words := args[1:]
			if words[0] == "--" { // kept by cobra: flag parsing already stopped at the host
				words = words[1:]
			}
			command := strings.Join(words, " ")
			if strings.TrimSpace(command) == "" {
				return errors.New("the command is empty")
			}
			if !cmd.Flags().Changed("cwd") {
				dir = h.RemotePath
			}
			sshArgs, err := sshx.RunArgs(a.withPolicy(h), dir, command)
			if err != nil {
				return err
			}
			_ = a.store.MarkUsed(cmd.Context(), h.ID)

			var stdin io.Reader = cmd.InOrStdin()
			if f, ok := stdin.(*os.File); ok && isTerminal(f) {
				stdin = nil // nothing piped in: don't wait on the keyboard
			}
			ctx := cmd.Context()
			if timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, timeout)
				defer cancel()
			}
			run := a.execRun
			if run == nil {
				run = runSSH
			}

			res := execResult{Host: h.Name, Dir: dir, Command: command}
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			var outBuf, errBuf *cappedBuffer
			if asJSON {
				outBuf, errBuf = &cappedBuffer{max: maxExecOutput}, &cappedBuffer{max: maxExecOutput}
				stdout, stderr = outBuf, errBuf
			}
			start := time.Now()
			code, err := run(ctx, sshArgs, stdin, stdout, stderr)
			if err != nil {
				return fmt.Errorf("ssh: %w", err)
			}
			res.DurationMS = time.Since(start).Milliseconds()
			if ctx.Err() == context.DeadlineExceeded {
				res.TimedOut, code = true, exitTimeout
			}
			res.ExitCode = code

			if asJSON {
				res.Stdout, res.Stderr = outBuf.buf.String(), errBuf.buf.String()
				res.Truncated = outBuf.truncated || errBuf.truncated
				if err := printJSON(cmd.OutOrStdout(), res); err != nil {
					return err
				}
			} else if res.TimedOut {
				fmt.Fprintf(cmd.ErrOrStderr(), "haven: %s: stopped after --timeout %s\n", h.Name, timeout)
			}
			if code != 0 {
				return &exitError{code: code}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false) // everything after the host belongs to the command
	f.StringVar(&dir, "cwd", "", "directory to run in (default: the host's remote path, else the login directory)")
	f.DurationVar(&timeout, "timeout", 0, "stop the command after this long, e.g. 30s or 5m (default: no limit)")
	f.BoolVar(&allowProd, "allow-production", false, "allow running on a production host")
	f.BoolVar(&asJSON, "json", false, "output JSON (exit_code, stdout, stderr, duration_ms, timed_out)")
	a.addAcceptNew(f)
	return cmd
}

// completeExecHost completes only the host; the command is the user's.
func (a *app) completeExecHost(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveDefault
	}
	return a.completeHosts(cmd, args, toComplete)
}
