package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/ProductionPanic/haven/v2/internal/hostkey"
	"github.com/ProductionPanic/haven/v2/internal/tui/theme"
)

type trustResult struct {
	Host    string            `json:"host"`
	Changed bool              `json:"changed"`
	Trusted *hostkey.KnownKey `json:"trusted,omitempty"`
	Report  hostkey.Report    `json:"host_key"`
}

func (a *app) trustCmd() *cobra.Command {
	var fingerprint string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "trust <host>",
		Short: "Show a host's key, or trust a new one after checking its fingerprint",
		Long: `Without --fingerprint, show the host keys the server offers now next to the
ones in known_hosts, under the name ssh looks up. Nothing changes.

With --fingerprint, make that key the host's known key: the host's other
entries in your known_hosts are removed (the old file is kept as
known_hosts.old) and the key is added. It is refused unless the server
offers a key with exactly that fingerprint right now.

A changed host key can mean the server was reinstalled, or that someone
is in between. Get the fingerprint from whoever runs the server, or from
the server itself (ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub on its
console), not from this output alone. For a key that isn't known yet,
--accept-new on check, file, cp and exec is enough.`,
		Example: `  haven trust acme
  haven trust acme --fingerprint SHA256:2b9Vx5h1yTl6...`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeHosts,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rejectAlias(args[0]); err != nil {
				return err
			}
			h, err := a.resolveStrict(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			r := a.diagnoseHostKey(cmd.Context(), h)
			res := trustResult{Host: h.Name, Report: r}
			out := cmd.OutOrStdout()

			if fingerprint == "" {
				if asJSON {
					return printJSON(out, res)
				}
				fmt.Fprint(out, hostkey.Describe(h.Name, r))
				if len(r.Server) > 0 && r.Status != hostkey.StatusOK {
					fmt.Fprintf(out, "\nNothing changed. Once you have checked the fingerprint with whoever runs the server:\n  haven trust %s --fingerprint <fingerprint>\n", h.Name)
				}
				return nil
			}
			if len(r.Server) == 0 {
				return fmt.Errorf("could not get the host keys of %s: %s", h.Name, r.Error)
			}
			if theme.IsProduction(h.Environment) {
				fmt.Fprintf(cmd.ErrOrStderr(), "haven: %s is a production host; only trust a new key you checked with whoever runs it\n", h.Name)
			}
			k, changed, err := hostkey.Trust(r, fingerprint)
			if err != nil {
				return err
			}
			res.Changed, res.Trusted = changed, &k
			if changed {
				res.Report = a.diagnoseHostKey(cmd.Context(), h)
				if res.Report.Status != hostkey.StatusOK {
					return errors.New("known_hosts was changed but ssh still doesn't match the key; run \"haven trust " + h.Name + "\" to see why")
				}
			}
			if asJSON {
				return printJSON(out, res)
			}
			if !changed {
				fmt.Fprintf(out, "%s is already trusted for %s (%s); nothing changed\n", k.Fingerprint, h.Name, k.Location())
				return nil
			}
			fmt.Fprintf(out, "trusted %s %s for %s (%s)\n", k.Type, k.Fingerprint, h.Name, k.Location())
			return nil
		},
	}
	cmd.Flags().StringVar(&fingerprint, "fingerprint", "", "the SHA256 fingerprint you checked; without it nothing changes")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}
