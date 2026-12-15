package cli

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// stat and hash compare files across hosts without putting their content in
// the output. SFTP has no server-side hashing, so hash streams the file and
// hashes it inside haven.

type statResult struct {
	Host     string    `json:"host,omitempty"`
	Path     string    `json:"path"`
	Type     string    `json:"type"` // file, dir or link
	Size     int64     `json:"size"`
	Mode     string    `json:"mode"`
	Modified time.Time `json:"modified"`
	Link     string    `json:"link,omitempty"`
	Broken   bool      `json:"broken,omitempty"` // symlink whose target is missing
}

func (a *app) fileStatCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "stat <location>...",
		Short: "Show type, size, permissions and modification time",
		Long: `Show what a file is without reading it: type, size, permissions, the full
modification time and, for a symlink, where it points (size and type then
describe the target). Locations may mix hosts and local paths. With --json
the output is an array, one object per location.`,
		Example: `  haven file stat acme:bootstrap/cache/config.php
  haven file stat ./.env acme:.env staging:.env --json`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: a.completeLocations,
		RunE: func(cmd *cobra.Command, args []string) error {
			conns := a.fileConns(cmd.Context(), false, false)
			defer conns.close()
			results := make([]statResult, 0, len(args))
			for _, arg := range args {
				t, err := conns.target(parseLocation(arg))
				if err != nil {
					return err
				}
				e, err := t.fs.Stat(t.path)
				if err != nil {
					return fmt.Errorf("%s: %w", t.display(), err)
				}
				r := statResult{Path: t.path, Type: "file", Size: e.Size, Mode: e.Mode.Perm().String(), Modified: e.ModTime, Link: e.Link, Broken: e.Broken}
				switch {
				case e.Link != "":
					r.Type = "link"
				case e.IsDir:
					r.Type = "dir"
				}
				if t.host != nil {
					r.Host = t.host.Name
				}
				results = append(results, r)
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return printJSON(out, results)
			}
			tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			for _, r := range results {
				name := r.Path
				if r.Host != "" {
					name = r.Host + ":" + r.Path
				}
				if r.Link != "" {
					name += " -> " + r.Link
				}
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", r.Type, r.Mode, r.Size, r.Modified.Format(time.RFC3339Nano), name)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

type hashResult struct {
	Host string `json:"host,omitempty"`
	Path string `json:"path"`
	Algo string `json:"algorithm"`
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}

var hashAlgos = map[string]func() hash.Hash{
	"sha256": sha256.New,
	"sha1":   sha1.New,
	"sha512": sha512.New,
	"md5":    md5.New,
}

func (a *app) fileHashCmd() *cobra.Command {
	var asJSON bool
	var algo string
	cmd := &cobra.Command{
		Use:   "hash <location>...",
		Short: "Print a checksum of files, to compare them across hosts",
		Long: `Print a checksum per file, like sha256sum: "<hash>  <location>". Use it to
check whether a file is the same on two servers or matches a local copy
without reading it. Locations may mix hosts and local paths. The file is
streamed to haven and hashed there (SFTP can't hash on the server), so a big
file takes as long as downloading it. Directories are refused.`,
		Example: `  haven file hash ./composer.lock acme:composer.lock staging:composer.lock
  haven file hash acme:public/build/manifest.json --algo md5 --json`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: a.completeLocations,
		RunE: func(cmd *cobra.Command, args []string) error {
			newHash, ok := hashAlgos[algo]
			if !ok {
				return fmt.Errorf("unknown --algo %q; use sha256, sha1, sha512 or md5", algo)
			}
			conns := a.fileConns(cmd.Context(), false, false)
			defer conns.close()
			results := make([]hashResult, 0, len(args))
			for _, arg := range args {
				t, err := conns.target(parseLocation(arg))
				if err != nil {
					return err
				}
				e, err := t.fs.Stat(t.path)
				if err != nil {
					return fmt.Errorf("%s: %w", t.display(), err)
				}
				if e.IsDir {
					return fmt.Errorf("%s is a directory; hash the files in it one by one", t.display())
				}
				f, err := t.fs.Open(t.path)
				if err != nil {
					return fmt.Errorf("%s: %w", t.display(), err)
				}
				h := newHash()
				n, err := io.Copy(h, f)
				f.Close()
				if err != nil {
					return fmt.Errorf("%s: %w", t.display(), err)
				}
				r := hashResult{Path: t.path, Algo: algo, Hash: hex.EncodeToString(h.Sum(nil)), Size: n}
				if t.host != nil {
					r.Host = t.host.Name
				}
				results = append(results, r)
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return printJSON(out, results)
			}
			for _, r := range results {
				name := r.Path
				if r.Host != "" {
					name = r.Host + ":" + r.Path
				}
				fmt.Fprintf(out, "%s  %s\n", r.Hash, name)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&algo, "algo", "sha256", "sha256, sha1, sha512 or md5")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.RegisterFlagCompletionFunc("algo", cobra.FixedCompletions([]string{"sha256", "sha1", "sha512", "md5"}, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}
