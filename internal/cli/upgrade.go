package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ProductionPanic/haven/v2/internal/upgrade"
)

// upgradeDeps are the outside world "haven upgrade" talks to; tests replace them.
type upgradeDeps struct {
	exe       func() (string, error)
	buildInfo func() (*debug.BuildInfo, bool)
	api       string
	client    *http.Client
	// run runs an upgrade command, or "haven --version" with stdout captured.
	run func(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error
	// lookPath finds the haven on PATH after an upgrade.
	lookPath func(string) (string, error)
}

func defaultUpgradeDeps() *upgradeDeps {
	return &upgradeDeps{
		exe:       os.Executable,
		buildInfo: debug.ReadBuildInfo,
		api:       upgrade.API,
		client:    http.DefaultClient,
		run: func(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Stdout, cmd.Stderr = stdout, stderr
			return cmd.Run()
		},
		lookPath: exec.LookPath,
	}
}

type upgradeResult struct {
	upgrade.Install
	Latest     string `json:"latest"`
	ReleaseURL string `json:"release_url"`
	Available  bool   `json:"update_available"`
	Hint       string `json:"hint,omitempty"`
}

func (a *app) upgradeCmd() *cobra.Command {
	var check, asJSON bool
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade haven to the newest release",
		Long: `Check GitHub for the newest haven release and, when it is newer, upgrade
with the tool haven was installed with:

  Homebrew      brew upgrade --cask productionpanic/tap/haven
  go install    go install github.com/ProductionPanic/haven/v2/cmd/haven@latest

The command is printed before it runs. A haven built from a checkout, or
downloaded from the releases page, isn't changed; haven says what to do
instead. --check only reports, and exits with status 1 when an update is
available.`,
		Example: `  haven upgrade
  haven upgrade --check
  haven upgrade --check --json`,
		Args:              cobra.NoArgs,
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil }, // no database needed
		SilenceErrors:     true,                                                // --check reports "update available" as status 1 quietly
		RunE: func(cmd *cobra.Command, _ []string) error {
			d := a.upgrade
			if d == nil {
				d = defaultUpgradeDeps()
			}
			exe, err := d.exe()
			if err != nil {
				return err
			}
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				exe = resolved
			}
			bi, _ := d.buildInfo()
			in := upgrade.Detect(exe, bi)

			rel, err := upgrade.Latest(cmd.Context(), d.client, d.api, in.Version)
			if err != nil {
				return err
			}
			res := upgradeResult{Install: in, Latest: rel.Version, ReleaseURL: rel.URL}
			res.Available = upgrade.Newer(in.Version, rel.Version)
			if res.ReleaseURL == "" {
				res.ReleaseURL = upgrade.ReleasesPage
			}
			switch {
			case in.Kind == upgrade.Source:
				res.Command = nil
				res.Hint = "this haven was built from source; update the checkout and rebuild: git pull && go install ./cmd/haven"
			case in.Kind == upgrade.Download:
				res.Hint = "download " + rel.Version + " for your platform from " + res.ReleaseURL + " and replace " + exe
			case res.Available && in.Kind == upgrade.GoInstall && upgrade.NewMajor(in.Version, rel.Version):
				res.Command = upgrade.MajorCommand(rel.Version)
				res.Hint = rel.Version + " is a new major version with a new module path; install it with: " + strings.Join(res.Command, " ")
			}

			out := cmd.OutOrStdout()
			if asJSON {
				if err := printJSON(out, res); err != nil {
					return err
				}
			}
			if !res.Available {
				if !asJSON {
					if in.Kind == upgrade.Source {
						fmt.Fprintf(out, "haven %s, built from source; the newest release is %s\n", in.Version, rel.Version)
					} else {
						fmt.Fprintf(out, "haven %s is the newest version\n", in.Version)
					}
				}
				return nil
			}
			if !asJSON {
				fmt.Fprintf(out, "haven %s → %s available (installed via %s)\n", in.Version, rel.Version, describeKind(in.Kind))
			}
			if check || asJSON {
				if !asJSON && res.Hint != "" {
					fmt.Fprintln(out, res.Hint)
				} else if !asJSON {
					fmt.Fprintf(out, "upgrade with: %s\n", strings.Join(res.Command, " "))
				}
				return &exitError{code: 1}
			}
			if res.Hint != "" { // nothing haven may run itself
				fmt.Fprintln(out, res.Hint)
				return &exitError{code: 1}
			}
			return a.runUpgrade(cmd, d, in, rel)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "only report whether a newer version exists (exit status 1 if so)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON; implies --check")
	return cmd
}

func describeKind(kind string) string {
	switch kind {
	case upgrade.Homebrew:
		return "Homebrew"
	case upgrade.GoInstall:
		return "go install"
	case upgrade.Source:
		return "a source build"
	}
	return "a download"
}

// runUpgrade runs the upgrade command and reports the version on PATH after it.
func (a *app) runUpgrade(cmd *cobra.Command, d *upgradeDeps, in upgrade.Install, rel upgrade.Release) error {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	fmt.Fprintf(out, "running: %s\n", strings.Join(in.Command, " "))
	if err := d.run(cmd.Context(), in.Command[0], in.Command[1:], out, errOut); err != nil {
		return fmt.Errorf("%s failed: %w", in.Command[0], err)
	}

	now := ""
	if bin, err := d.lookPath("haven"); err == nil {
		var buf bytes.Buffer
		if d.run(cmd.Context(), bin, []string{"--version"}, &buf, io.Discard) == nil {
			if f := strings.Fields(buf.String()); len(f) > 0 {
				now = f[len(f)-1]
			}
		}
	}
	switch {
	case now == rel.Version:
		fmt.Fprintf(out, "haven is now %s\n", now)
	case in.Kind == upgrade.Homebrew:
		fmt.Fprintf(out, "haven on your PATH is still %s; Homebrew may not know %s yet: run \"brew update\" and \"haven upgrade\" again\n", dashIfEmpty(now), rel.Version)
	default:
		fmt.Fprintf(out, "haven on your PATH reports %s, not %s; the Go proxy can take a few minutes to see a new release, or another haven comes first on your PATH\n", dashIfEmpty(now), rel.Version)
	}
	return nil
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
