// Package cli wires haven's cobra commands together.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"charm.land/fang/v2"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/ProductionPanic/haven/v2/internal/check"
	"github.com/ProductionPanic/haven/v2/internal/hostkey"
	"github.com/ProductionPanic/haven/v2/internal/match"
	"github.com/ProductionPanic/haven/v2/internal/sshx"
	"github.com/ProductionPanic/haven/v2/internal/store"
	"github.com/ProductionPanic/haven/v2/internal/tui"
	"github.com/ProductionPanic/haven/v2/internal/tui/picker"
	"github.com/ProductionPanic/haven/v2/internal/vfs"
)

// app carries state shared by all commands.
type app struct {
	dbPath   string
	store    *store.Store
	checkRun check.Runner // nil means check.SSH
	execRun  execRunner   // nil means runSSH
	// hostKeyRun runs ssh -G and ssh-keyscan; nil means hostkey.Exec.
	hostKeyRun hostkey.Runner
	// acceptNew adds StrictHostKeyChecking=accept-new to ssh calls.
	acceptNew bool
	// upgrade is what "haven upgrade" talks to; nil means the real thing.
	upgrade *upgradeDeps
	// interactive reports whether haven can ask questions; nil means the
	// real check.
	interactive func() bool
	// dial opens an SFTP session to a host; nil means sshx.DialSFTP.
	dial func(context.Context, store.Host) (*vfs.RemoteFS, error)
}

// Execute runs the haven command line.
func Execute(ctx context.Context) error {
	a := &app{}
	root := a.rootCmd()
	defer a.close()
	return fang.Execute(ctx, root,
		fang.WithVersion(version()),
		fang.WithErrorHandler(errorHandler),
	)
}

// errorHandler is fang's default handler without the capitalisation,
// which mangles host names in messages.
func errorHandler(w io.Writer, styles fang.Styles, err error) {
	if silent(err) {
		return
	}
	styles.ErrorText = styles.ErrorText.UnsetTransform()
	fang.DefaultErrorHandler(w, styles, err)
}

func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "dev"
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "haven [query]",
		Short: "Find and connect to your servers",
		Long: `haven keeps a list of servers and connects to them over ssh.

Without arguments, haven opens the host manager. With a query, it
connects straight away when exactly one host matches and opens a picker
otherwise. Results are ranked by how often and how
recently you used them. Use "haven ssh <query>" when a host is named like
one of the subcommands.`,
		Example: `  haven                    # open the host manager
  haven acme               # connect to acme-shop.example
  haven @staging           # connect to this project's staging server (see "haven link")
  haven get acme           # print web@server for use in scripts
  haven add                # add a host interactively
  haven check              # check that every ssh login still works
  scp dump.sql $(haven get acme):/tmp/`,
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: a.completeTargets,
		SilenceUsage:      true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return a.open()
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return a.ui(cmd.Context())
			}
			return a.connect(cmd.Context(), strings.Join(args, " "))
		},
	}
	root.PersistentFlags().StringVar(&a.dbPath, "db", "", "database path (default $HAVEN_DB or ~/.config/haven/haven.db)")
	root.AddCommand(
		a.sshCmd(),
		a.uiCmd(),
		a.getCmd(),
		a.lsCmd(),
		a.addCmd(),
		a.editCmd(),
		a.rmCmd(),
		a.checkCmd(),
		a.execCmd(),
		a.trustCmd(),
		a.upgradeCmd(),
		a.importCmd(),
		a.exportCmd(),
		a.cpCmd(),
		a.filesCmd(),
		a.fileCmd(),
		a.serversCmd(),
		a.linkCmd(),
		a.llmCmd(),
	)
	return root
}

// reserved reports whether name collides with a subcommand.
func reserved(name string) bool {
	switch strings.ToLower(name) {
	case "ssh", "get", "ls", "add", "edit", "rm", "import", "export", "completion", "help", "ui", "files", "cp", "man", "check", "file", "servers", "llm", "exec", "trust", "upgrade", "link":
		return true
	}
	return false
}

func (a *app) sshCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "ssh <query>",
		Short:             "Connect to a host (works even for hosts named like a subcommand)",
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: a.completeTargets,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.connect(cmd.Context(), strings.Join(args, " "))
		},
	}
}

// open opens the database.
func (a *app) open() error {
	if a.store != nil {
		return nil
	}
	path := a.dbPath
	if path == "" {
		var err error
		if path, err = store.DefaultPath(); err != nil {
			return err
		}
	}
	s, err := store.Open(path)
	if err != nil {
		return err
	}
	a.store = s
	return nil
}

func (a *app) close() {
	if a.store != nil {
		a.store.Close()
		a.store = nil
	}
}

// resolve turns a query into a single host, opening the picker when the
// query is empty or ambiguous. An alias (@name) gives the host as the
// project uses it, see resolveAlias.
func (a *app) resolve(ctx context.Context, query string) (store.Host, error) {
	if isAlias(query) {
		return a.resolveAlias(ctx, query)
	}
	hosts, err := a.store.List(ctx, "")
	if err != nil {
		return store.Host{}, err
	}
	if len(hosts) == 0 {
		return store.Host{}, errors.New(`no hosts yet; add one with "haven add"`)
	}
	now := time.Now()
	matches := match.Find(hosts, query, now)
	title := "Haven hosts"
	switch {
	case len(matches) == 1 && query != "":
		return matches[0], nil
	case len(matches) == 0:
		matches = match.Rank(hosts, now)
		title = fmt.Sprintf("No match for %q", query)
	case query != "":
		title = fmt.Sprintf("%d hosts match %q", len(matches), query)
	}
	if !interactive() {
		return store.Host{}, ambiguousError(query, matches)
	}
	return picker.Pick(title, matches)
}

// resolveStrict is resolve without any interaction: a query must match
// exactly one host, otherwise the error lists the candidates.
func (a *app) resolveStrict(ctx context.Context, query string) (store.Host, error) {
	if isAlias(query) {
		return a.resolveAlias(ctx, query)
	}
	hosts, err := a.store.List(ctx, "")
	if err != nil {
		return store.Host{}, err
	}
	matches := match.Find(hosts, query, time.Now())
	switch len(matches) {
	case 0:
		return store.Host{}, fmt.Errorf(`no host matches %q; run "haven servers" to see the available hosts`, query)
	case 1:
		return matches[0], nil
	}
	return store.Host{}, ambiguousError(query, matches)
}

// withPolicy applies --accept-new to h. The option goes after the host's
// own extra args, so a host that sets StrictHostKeyChecking keeps it (ssh
// uses the first value it sees).
func (a *app) withPolicy(h store.Host) store.Host {
	if a.acceptNew {
		h.ExtraArgs = strings.TrimSpace(h.ExtraArgs + " -o StrictHostKeyChecking=accept-new")
	}
	return h
}

func (a *app) addAcceptNew(f *pflag.FlagSet) {
	f.BoolVar(&a.acceptNew, "accept-new", false, "add a host key that isn't in known_hosts yet (never accepts a changed key)")
}

func (a *app) keyRunner() hostkey.Runner {
	if a.hostKeyRun != nil {
		return a.hostKeyRun
	}
	return hostkey.Exec
}

// diagnoseHostKey compares h's host key with known_hosts.
func (a *app) diagnoseHostKey(ctx context.Context, h store.Host) hostkey.Report {
	h = a.withPolicy(h)
	opts, err := sshx.Options(h)
	if err != nil {
		return hostkey.Report{Status: hostkey.StatusError, Error: err.Error()}
	}
	return hostkey.Diagnose(ctx, a.keyRunner(), opts, h.Target())
}

// dialHost opens an SFTP session to h.
func (a *app) dialHost(ctx context.Context, h store.Host) (*vfs.RemoteFS, error) {
	h = a.withPolicy(h)
	if a.dial != nil {
		return a.dial(ctx, h)
	}
	return sshx.DialSFTP(ctx, h)
}

func ambiguousError(query string, hosts []store.Host) error {
	if len(hosts) > 10 {
		hosts = hosts[:10]
	}
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = h.Name
	}
	return fmt.Errorf("%q is ambiguous: %s", query, strings.Join(names, ", "))
}

func isTerminal(f *os.File) bool { return term.IsTerminal(f.Fd()) }

// interactive reports whether a TUI can be shown: either stdin is a
// terminal or the controlling terminal can be opened (Bubble Tea falls back
// to /dev/tty, which is what makes `ssh $(haven get foo)` work).
func interactive() bool {
	if isTerminal(os.Stdin) {
		return true
	}
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	tty.Close()
	return true
}

func (a *app) uiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ui",
		Short: "Open the host manager (also what plain \"haven\" does)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.ui(cmd.Context())
		},
	}
}

// ui runs the full-screen host manager and connects to the host chosen there.
func (a *app) ui(ctx context.Context) error {
	if !interactive() {
		return errors.New("the host manager needs a terminal")
	}
	h, err := tui.Run(ctx, a.store)
	if err != nil || h == nil {
		return err
	}
	return a.exec(ctx, *h)
}

func (a *app) connect(ctx context.Context, query string) error {
	h, err := a.resolve(ctx, query)
	if errors.Is(err, picker.ErrCancelled) {
		return nil
	}
	if err != nil {
		return err
	}
	return a.exec(ctx, h)
}

// exec records the connection and replaces haven with ssh.
func (a *app) exec(ctx context.Context, h store.Host) error {
	args, err := sshx.ConnectArgs(h)
	if err != nil {
		return err
	}
	if err := a.store.MarkUsed(ctx, h.ID); err != nil {
		return err
	}
	a.close() // exec never returns, so deferred cleanup won't run
	return sshx.Exec(args)
}

func (a *app) completeHosts(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	if err := a.open(); err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	hosts, err := a.store.List(cmd.Context(), "")
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	var out []cobra.Completion
	prefix := strings.ToLower(toComplete)
	for _, h := range match.Rank(hosts, time.Now()) {
		if strings.HasPrefix(strings.ToLower(h.Name), prefix) {
			out = append(out, cobra.CompletionWithDesc(h.Name, h.Target()))
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}
