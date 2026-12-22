package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/ProductionPanic/haven/v2/internal/check"
	"github.com/ProductionPanic/haven/v2/internal/match"
	"github.com/ProductionPanic/haven/v2/internal/store"
	"github.com/ProductionPanic/haven/v2/internal/tui/theme"
)

// maxParallel caps --parallel, like the ssh check.
const maxParallel = check.Workers

// Statuses of a host in a multi-host exec.
const (
	statusOK          = "ok"
	statusFailed      = "failed"      // non-zero exit, or ssh could not connect
	statusTimeout     = "timeout"     // stopped by --timeout
	statusSkipped     = "skipped"     // production host without --allow-production
	statusNotRun      = "not run"     // --fail-fast or ctrl-c stopped the run first
	statusInterrupted = "interrupted" // was running when ctrl-c came
)

type manyResult struct {
	execResult
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"` // why a host was skipped or not run
}

// selectHosts picks the hosts for a multi-host exec and returns the words
// that make up the command.
func (a *app) selectHosts(ctx context.Context, args []string, o execOptions) ([]store.Host, []string, error) {
	if o.tag != "" {
		hosts, err := a.store.List(ctx, o.tag)
		if err != nil {
			return nil, nil, err
		}
		if len(hosts) == 0 {
			return nil, nil, fmt.Errorf("no host has the tag %q", o.tag)
		}
		return hosts, args, nil
	}
	if o.all {
		if isAlias(args[0]) {
			return nil, nil, errors.New("--all takes a search, not an @name; list several as @one,@two")
		}
		hosts, err := a.store.List(ctx, "")
		if err != nil {
			return nil, nil, err
		}
		hosts = match.Find(hosts, args[0], time.Now())
		if len(hosts) == 0 {
			return nil, nil, fmt.Errorf(`no host matches %q; run "haven servers" to see the available hosts`, args[0])
		}
		return hosts, args[1:], nil
	}
	var hosts []store.Host
	// Two links can be two projects on one host, so the directory counts too.
	type place struct {
		id  int64
		dir string
	}
	seen := map[place]int{}
	for _, q := range strings.Split(args[0], ",") {
		if q = strings.TrimSpace(q); q == "" {
			continue
		}
		h, err := a.resolveStrict(ctx, q)
		if err != nil {
			return nil, nil, err
		}
		at := place{h.ID, h.RemotePath}
		i, dup := seen[at]
		if !dup {
			seen[at] = len(hosts)
			hosts = append(hosts, h)
		} else if theme.IsProduction(h.Environment) {
			hosts[i].Environment = h.Environment // named twice: the strictest wins
		}
	}
	if len(hosts) == 0 {
		return nil, nil, errors.New("the host list is empty")
	}
	return hosts, args[1:], nil
}

// lockedWriter serialises writes from parallel hosts.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (a *app) execMany(cmd *cobra.Command, args []string, o execOptions) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	hosts, words, err := a.selectHosts(ctx, args, o)
	if err != nil {
		return err
	}
	command := commandWords(words)
	if strings.TrimSpace(command) == "" {
		return errors.New("the command is empty")
	}

	// Every host gets the same stdin, so read it once.
	var input []byte
	in := cmd.InOrStdin()
	if f, ok := in.(*os.File); !ok || !isTerminal(f) {
		if input, err = io.ReadAll(io.LimitReader(in, maxContent+1)); err != nil {
			return err
		}
		if len(input) > maxContent {
			return errors.New("stdin is larger than 10 MiB")
		}
	}

	results := make([]manyResult, len(hosts))
	var todo []int
	for i, h := range hosts {
		results[i] = manyResult{execResult: execResult{Host: h.Name, Command: command}, Status: statusNotRun}
		if theme.IsProduction(h.Environment) && !o.allowProd {
			results[i].Status, results[i].Reason = statusSkipped, "production host; pass --allow-production to include it"
			continue
		}
		todo = append(todo, i)
	}
	if len(todo) == 0 {
		return errors.New("every selected host is a production host; pass --allow-production to run there, but only when the user asked for it")
	}

	out := cmd.OutOrStdout()
	var mu sync.Mutex
	shared := lockedWriter{&mu, out}
	var failed atomic.Bool
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(o.parallel, len(todo)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				a.runListed(ctx, hosts[i], &results[i], command, o, input, out, shared, &mu, &failed)
			}
		}()
	}
	for _, i := range todo {
		if ctx.Err() != nil || (o.failFast && failed.Load()) {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	for i := range results {
		if results[i].Status == statusNotRun {
			if ctx.Err() != nil {
				results[i].Reason = "stopped by ctrl-c"
			} else {
				results[i].Reason = "stopped by --fail-fast"
			}
		}
	}

	if o.asJSON {
		if err := printJSON(out, results); err != nil {
			return err
		}
	} else if err := printManySummary(out, results); err != nil {
		return err
	}
	bad := 0
	for _, r := range results {
		switch r.Status {
		case statusFailed, statusTimeout, statusInterrupted, statusNotRun:
			bad++
		}
	}
	if ctx.Err() != nil {
		return &exitError{code: 130, err: errors.New("interrupted")}
	}
	if bad > 0 {
		return &exitError{code: 1}
	}
	return nil
}

// runListed runs one host of a multi-host exec and fills in r. Sequential
// text output streams under a header; parallel output is collected and
// printed as one block per host so lines from hosts don't mix.
func (a *app) runListed(ctx context.Context, h store.Host, r *manyResult, command string, o execOptions, input []byte, out io.Writer, shared lockedWriter, mu *sync.Mutex, failed *atomic.Bool) {
	if ctx.Err() != nil || (o.failFast && failed.Load()) {
		return
	}
	header := fmt.Sprintf("==> %s (%s) <==\n", h.Name, h.Target())
	var stdout, stderr io.Writer
	var outBuf, errBuf *cappedBuffer
	var block bytes.Buffer
	switch {
	case o.asJSON:
		outBuf, errBuf = &cappedBuffer{max: maxExecOutput}, &cappedBuffer{max: maxExecOutput}
		stdout, stderr = outBuf, errBuf
	case o.parallel == 1:
		fmt.Fprint(out, header)
		stdout, stderr = shared, shared
	default:
		block.WriteString(header)
		stdout, stderr = &block, &block
	}

	res, err := a.runOne(ctx, h, command, o, bytes.NewReader(input), stdout, stderr)
	r.execResult = res
	switch {
	case err != nil:
		r.Status, r.Reason, r.ExitCode = statusFailed, err.Error(), exitSSH
	case res.TimedOut:
		r.Status = statusTimeout
	case ctx.Err() != nil:
		r.Status = statusInterrupted
	case res.ExitCode != 0:
		r.Status = statusFailed
	default:
		r.Status = statusOK
	}
	if r.Status != statusOK {
		failed.Store(true)
	}
	if outBuf != nil {
		r.Stdout, r.Stderr = outBuf.buf.String(), errBuf.buf.String()
		r.Truncated = outBuf.truncated || errBuf.truncated
	}
	if !o.asJSON && o.parallel > 1 {
		mu.Lock()
		out.Write(block.Bytes())
		mu.Unlock()
	}
}

func printManySummary(out io.Writer, results []manyResult) error {
	fmt.Fprintln(out)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATUS\tEXIT\tDURATION\tNOTE")
	for _, r := range results {
		exit, dur := "-", "-"
		if r.Status != statusSkipped && r.Status != statusNotRun {
			if r.ExitCode >= 0 {
				exit = fmt.Sprint(r.ExitCode)
			}
			dur = (time.Duration(r.DurationMS) * time.Millisecond).Round(100 * time.Millisecond).String()
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Host, r.Status, exit, dur, dash(r.Reason))
	}
	return tw.Flush()
}
