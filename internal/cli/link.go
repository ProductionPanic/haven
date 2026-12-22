package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/ProductionPanic/haven/v2/internal/project"
	"github.com/ProductionPanic/haven/v2/internal/sshx"
	"github.com/ProductionPanic/haven/v2/internal/store"
	"github.com/ProductionPanic/haven/v2/internal/tui/picker"
	"github.com/ProductionPanic/haven/v2/internal/tui/theme"
)

func (a *app) canAsk() bool {
	if a.interactive != nil {
		return a.interactive()
	}
	return interactive()
}

func (a *app) linkCmd() *cobra.Command {
	var dir, env string
	var force bool
	cmd := &cobra.Command{
		Use:   "link [name] [query]",
		Short: "Link this project to a host, in a .haven file",
		Long: `Write a host to the .haven file of the project you are in, under a name
such as "production" or "staging". "haven servers --here" then lists just the
project's servers, from any directory inside it.

haven updates the nearest .haven file in this directory or above it, and
creates one here when there is none. Without a name or query it asks.

The file is meant to be committed. It holds the login (user@host), the
project's path on the server and the environment, but no keys or ssh
options. Everyone who uses it needs the host in their own haven; haven never
connects to a login that is only in the file.`,
		Example: `  haven link                               # asks for a name and a host
  haven link production acme-shop
  haven link staging acme-staging --path /var/www/staging
  haven link worker acme-worker --env production`,
		Args: cobra.MaximumNArgs(2),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
			switch len(args) {
			case 0:
				return []cobra.Completion{"production", "staging", "development"}, cobra.ShellCompDirectiveNoFileComp
			case 1:
				return a.completeHosts(cmd, args, toComplete)
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 2 && !a.canAsk() {
				return errors.New("without a terminal, pass a name and a host: haven link staging acme-staging")
			}
			// Read the file first, so a broken one is reported before any questions.
			file, err := projectFile()
			if errors.Is(err, project.ErrNotFound) {
				wd, err := os.Getwd()
				if err != nil {
					return err
				}
				file = project.File{Path: filepath.Join(wd, project.FileName)}
			} else if err != nil {
				return err
			}

			var name, query string
			if len(args) > 0 {
				name = args[0]
			} else if name, err = askLinkName(); err != nil || name == "" {
				return err
			}
			if err := project.ValidName(name); err != nil {
				return err
			}
			if len(args) > 1 {
				query = args[1]
				if err := rejectAlias(query); err != nil {
					return err
				}
			}
			var h store.Host
			if a.canAsk() {
				h, err = a.resolve(cmd.Context(), query)
			} else {
				h, err = a.resolveStrict(cmd.Context(), query)
			}
			if errors.Is(err, picker.ErrCancelled) {
				return nil
			}
			if err != nil {
				return err
			}

			l := project.Link{
				Name: name, User: h.User, Hostname: h.Hostname, Port: h.Port,
				Path: h.RemotePath, Environment: env,
			}
			if cmd.Flags().Changed("path") {
				l.Path = dir
			}
			// Say what the name doesn't, so it also holds for colleagues.
			if !cmd.Flags().Changed("env") && project.NameEnv(name) == "" {
				l.Environment = h.Environment
			}

			errOut := cmd.ErrOrStderr()
			if old, ok := file.Get(name); ok && !force && !sameLink(old, l) {
				if !a.canAsk() {
					return fmt.Errorf("%s already links %s to %s; pass --force to replace it", file.Path, name, old.Host())
				}
				yes := false
				err := huh.NewForm(huh.NewGroup(huh.NewConfirm().
					Title(fmt.Sprintf("Replace %s (%s) with %s?", name, describe(old), describe(l))).
					Affirmative("Replace").Negative("Cancel").Value(&yes))).
					WithOutput(os.Stderr).Run()
				if err != nil && !errors.Is(err, huh.ErrUserAborted) {
					return err
				}
				if !yes {
					return nil
				}
			}
			if err := project.Save(file.Path, l); err != nil {
				return err
			}
			fmt.Fprintf(errOut, "Linked %s to %s (%s) in %s\n", name, h.Name, describe(l), file.Path)
			warnEnvMismatch(cmd, l, h)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&dir, "path", "", "project directory on the server (default the host's remote path)")
	f.StringVarP(&env, "env", "e", "", "environment, when the name doesn't say it: production, staging, ...")
	f.BoolVar(&force, "force", false, "replace an existing link without asking")
	return cmd
}

func askLinkName() (string, error) {
	name := "production"
	err := huh.NewForm(huh.NewGroup(huh.NewInput().Title("Link name").
		Description("What this server is for the project: production, staging, ...").
		Validate(project.ValidName).Value(&name))).
		WithOutput(os.Stderr).Run()
	if errors.Is(err, huh.ErrUserAborted) {
		return "", nil
	}
	return name, err
}

func sameLink(a, b project.Link) bool {
	return a.Host() == b.Host() && a.Path == b.Path && a.Environment == b.Environment
}

func describe(l project.Link) string {
	if l.Path == "" {
		return l.Host()
	}
	return l.Host() + ", " + l.Path
}

// warnEnvMismatch tells the user when the link and the host disagree about
// the environment.
func warnEnvMismatch(cmd *cobra.Command, l project.Link, h store.Host) {
	w := cmd.ErrOrStderr()
	env := l.Env()
	switch {
	case theme.IsProduction(h.Environment) && env != "" && !project.SameEnv(env, h.Environment):
		fmt.Fprintf(w, "Warning: %s is a production host in haven, but this link says %s. haven keeps treating it as production.\n", h.Name, env)
	case l.Production(h) && !theme.IsProduction(h.Environment):
		fmt.Fprintf(w, "Warning: this link says production, but %s is %s in haven, so commands that use the name %s are not guarded. Fix that with: haven edit %s --env production\n",
			h.Name, envOrNone(h.Environment), h.Name, sshx.Quote(h.Name))
	case env != "" && h.Environment != "" && !project.SameEnv(env, h.Environment):
		fmt.Fprintf(w, "Warning: this link says %s, but %s is %s in haven.\n", env, h.Name, h.Environment)
	}
}

func envOrNone(env string) string {
	if env == "" {
		return "without an environment"
	}
	return env
}

// projectFile loads the .haven file of the current directory's project.
func projectFile() (project.File, error) {
	wd, err := os.Getwd()
	if err != nil {
		return project.File{}, err
	}
	p, err := project.Find(wd)
	if err != nil {
		return project.File{}, err
	}
	return project.Load(p)
}

// addHint returns the command that adds the host a link needs. The values
// come from a file someone else may have written, so they are quoted.
func addHint(l project.Link) string {
	target := l.Hostname
	if l.User != "" {
		target = l.User + "@" + target
	}
	parts := []string{"haven", "add", sshx.Quote(l.Hostname), sshx.Quote(target)}
	if l.Port != 0 && l.Port != 22 {
		parts = append(parts, "--port", strconv.Itoa(l.Port))
	}
	if l.Path != "" {
		parts = append(parts, "--path", sshx.Quote(l.Path))
	}
	if env := l.Env(); env != "" {
		parts = append(parts, "--env", sshx.Quote(env))
	}
	return strings.Join(parts, " ")
}

// linkError adds what to do about a link without a host.
func linkError(err error) error {
	var none *project.NoHostError
	if errors.As(err, &none) {
		return fmt.Errorf("%w; if you trust this project, add it with: %s", err, addHint(none.Link))
	}
	return err
}

// linkedServer is a serverInfo with what the project says about it.
type linkedServer struct {
	Link string `json:"link"`
	Path string `json:"path,omitempty"` // the project's directory on the server
	serverInfo
}

// serversHere prints the servers of the current project. Links without a
// host are reported on stderr; it only fails when none has one.
func (a *app) serversHere(cmd *cobra.Command) error {
	file, err := projectFile()
	if err != nil {
		return err
	}
	if len(file.Links) == 0 {
		return fmt.Errorf(`%s has no links; add one with "haven link"`, file.Path)
	}
	hosts, err := a.store.List(cmd.Context(), "")
	if err != nil {
		return err
	}
	out := []linkedServer{}
	for _, l := range file.Links {
		h, err := l.Match(hosts)
		if err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), linkError(err))
			continue
		}
		s := linkedServer{Link: l.Name, Path: l.Dir(h), serverInfo: newServerInfo(h)}
		s.Production = l.Production(h)
		out = append(out, s)
	}
	if len(out) == 0 {
		return fmt.Errorf("none of the links in %s could be matched to a host", file.Path)
	}
	return printJSON(cmd.OutOrStdout(), out)
}
