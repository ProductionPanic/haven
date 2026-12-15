package cli

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ProductionPanic/haven/v2/internal/vfs"
)

// tail and grep read only, so they never need --allow-production. grep
// matches inside haven while the file streams over SFTP: it works on hosts
// that only allow SFTP and never runs anything on the server.

const (
	defaultTailLines = 100
	defaultGrepMax   = 1000
	// maxGrepLine cuts very long lines (minified files, JSON logs) in grep output.
	maxGrepLine = 4 << 10
	// tailChunk is how much tail reads per step, backwards from the end.
	tailChunk = 64 << 10
)

// exitError makes haven exit with a given status. With a nil err nothing is
// printed (grep's "no matches").
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit status %d", e.code)
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

// ExitCode is the process exit status for an error returned by Execute.
func ExitCode(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return 1
}

// silent reports whether err should not be printed.
func silent(err error) bool {
	var ee *exitError
	return errors.As(err, &ee) && ee.err == nil
}

// gzipMagic starts every gzip stream.
var gzipMagic = []byte{0x1f, 0x8b}

// textReader returns r decompressed when it starts with the gzip magic
// bytes, and whether it was compressed.
func textReader(r io.Reader) (*bufio.Reader, bool, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	head, _ := br.Peek(2)
	if len(head) < 2 || head[0] != gzipMagic[0] || head[1] != gzipMagic[1] {
		return br, false, nil
	}
	zr, err := gzip.NewReader(br)
	if err != nil {
		return nil, true, fmt.Errorf("gzip: %w", err)
	}
	return bufio.NewReaderSize(zr, 64<<10), true, nil
}

// ---- tail ----

type tailResult struct {
	Host       string    `json:"host,omitempty"`
	Path       string    `json:"path"`
	Size       int64     `json:"size"`
	Modified   time.Time `json:"modified"`
	Compressed bool      `json:"compressed"`
	Lines      int       `json:"lines"`
	Truncated  bool      `json:"truncated"` // fewer lines than asked: the byte limit was hit
	Content    string    `json:"content"`
}

// tailLines returns the last n lines of the first size bytes of r, reading
// backwards in chunks, and at most maxBytes bytes of them.
func tailLines(r io.ReaderAt, size int64, n, maxBytes int) (string, int, bool, error) {
	var buf []byte
	end := size
	for end > 0 {
		start := max(0, end-tailChunk)
		chunk := make([]byte, end-start)
		if _, err := r.ReadAt(chunk, start); err != nil && err != io.EOF {
			return "", 0, false, err
		}
		buf = append(chunk, buf...)
		end = start
		// one newline more than lines wanted, not counting a final one
		body := buf
		if len(body) > 0 && body[len(body)-1] == '\n' {
			body = body[:len(body)-1]
		}
		if strings.Count(string(body), "\n") >= n || len(buf) > maxBytes {
			break
		}
	}
	return lastLines(string(buf), n, maxBytes)
}

// lastLines keeps the last n lines of s, within maxBytes.
func lastLines(s string, n, maxBytes int) (string, int, bool, error) {
	lines := strings.SplitAfter(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	truncated := false
	total := 0
	keep := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if total+len(lines[i]) > maxBytes {
			truncated = true
			break
		}
		total += len(lines[i])
		keep = i
	}
	if truncated && keep == len(lines) && len(lines) > 0 { // one line over the limit: keep its end
		last := lines[len(lines)-1]
		return last[len(last)-maxBytes:], 1, true, nil
	}
	out := strings.Join(lines[keep:], "")
	if looksBinary([]byte(out)) {
		return "", 0, false, errors.New("binary file; not showing it")
	}
	return out, len(lines) - keep, truncated, nil
}

// tailStream keeps the last n lines of a stream (a gzip file can't seek).
func tailStream(r *bufio.Reader, n, maxBytes int) (string, int, bool, error) {
	if head, _ := r.Peek(8000); looksBinary(head) {
		return "", 0, false, errors.New("binary file; not showing it")
	}
	ring := make([]string, 0, n)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			if len(ring) == n {
				ring = ring[1:]
			}
			if len(line) > maxBytes { // keep memory bounded on huge lines
				line = line[len(line)-maxBytes:]
			}
			ring = append(ring, line)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", 0, false, err
		}
	}
	return lastLines(strings.Join(ring, ""), n, maxBytes)
}

func (a *app) fileTailCmd() *cobra.Command {
	var asJSON bool
	var lines, maxBytes int
	cmd := &cobra.Command{
		Use:   "tail <location>",
		Short: "Print the last lines of a file (also .gz)",
		Long: `Print the last --lines lines of a text file. It reads backwards from the end,
so a large log is as fast as a small one. Gzip-compressed files (rotated logs)
are recognised by their content and unpacked; those are read from the start.
Output stops at --max-bytes (default 1 MiB). Reading never needs
--allow-production.`,
		Example: `  haven file tail acme:storage/logs/laravel.log
  haven file tail acme:/var/log/nginx/error.log --lines 500
  haven file tail acme:/var/log/nginx/access.log.2.gz --json`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeLocations,
		RunE: func(cmd *cobra.Command, args []string) error {
			if lines < 1 || maxBytes < 1 {
				return errors.New("--lines and --max-bytes must be positive")
			}
			conns := a.fileConns(cmd.Context(), false, false)
			defer conns.close()
			t, err := conns.target(parseLocation(args[0]))
			if err != nil {
				return err
			}
			e, err := t.fs.Stat(t.path)
			if err != nil {
				return err
			}
			if e.IsDir {
				return fmt.Errorf("%s is a directory; list it with \"haven file list\"", t.display())
			}
			f, err := t.fs.Open(t.path)
			if err != nil {
				return err
			}
			defer f.Close()

			res := tailResult{Path: t.path, Size: e.Size, Modified: e.ModTime}
			if t.host != nil {
				res.Host = t.host.Name
			}
			head := make([]byte, 2)
			n, _ := io.ReadFull(f, head)
			res.Compressed = n == 2 && head[0] == gzipMagic[0] && head[1] == gzipMagic[1]
			ra, seekable := f.(io.ReaderAt)
			switch {
			case res.Compressed || !seekable:
				var src io.Reader = io.MultiReader(strings.NewReader(string(head[:n])), f)
				br, _, err := textReader(src)
				if err != nil {
					return fmt.Errorf("%s: %w", t.display(), err)
				}
				res.Content, res.Lines, res.Truncated, err = tailStream(br, lines, maxBytes)
				if err != nil {
					return fmt.Errorf("%s: %w", t.display(), err)
				}
			default:
				res.Content, res.Lines, res.Truncated, err = tailLines(ra, e.Size, lines, maxBytes)
				if err != nil {
					return fmt.Errorf("%s: %w", t.display(), err)
				}
			}

			out := cmd.OutOrStdout()
			if asJSON {
				return printJSON(out, res)
			}
			if _, err := io.WriteString(out, res.Content); err != nil {
				return err
			}
			if res.Truncated {
				fmt.Fprintf(cmd.ErrOrStderr(), "haven: %s: showing %d lines, the rest is over --max-bytes\n", t.display(), res.Lines)
			}
			return nil
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "n", defaultTailLines, "number of lines")
	cmd.Flags().IntVar(&maxBytes, "max-bytes", defaultMaxRead, "maximum number of bytes to print")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON (path, size, compressed, lines, truncated, content)")
	return cmd
}

// ---- grep ----

type grepMatch struct {
	Path   string   `json:"path"`
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

type grepResult struct {
	Host      string      `json:"host,omitempty"`
	Location  string      `json:"location"`
	Files     int         `json:"files_searched"`
	Skipped   []string    `json:"skipped,omitempty"` // binary or unreadable files
	Matches   []grepMatch `json:"matches"`
	Truncated bool        `json:"truncated"` // stopped at --max or --max-bytes
}

// grepper searches files and collects matches within its limits.
type grepper struct {
	re       *regexp.Regexp
	context  int
	max      int
	maxBytes int
	bytes    int
	res      grepResult
}

func (g *grepper) full() bool { return g.res.Truncated }

func cutLine(s string) string {
	if len(s) > maxGrepLine {
		return s[:maxGrepLine] + "…"
	}
	return s
}

// search scans one stream. It returns an error only for read errors.
func (g *grepper) search(name string, r io.Reader) error {
	br, _, err := textReader(r)
	if err != nil {
		return err
	}
	if head, _ := br.Peek(8000); looksBinary(head) {
		g.res.Skipped = append(g.res.Skipped, name+" (binary)")
		return nil
	}
	g.res.Files++
	var before []string // the last g.context lines before the current one
	var open *grepMatch // match still collecting after-context
	for n := 1; ; n++ {
		raw, err := br.ReadString('\n')
		if raw != "" {
			full := strings.TrimRight(raw, "\r\n")
			line := cutLine(full)
			switch {
			case g.re.MatchString(full):
				if len(g.res.Matches) >= g.max || g.bytes+len(line) > g.maxBytes {
					g.res.Truncated = true
					return nil
				}
				m := grepMatch{Path: name, Line: n, Text: line}
				if len(before) > 0 {
					m.Before = append([]string(nil), before...)
				}
				g.bytes += len(line)
				g.res.Matches = append(g.res.Matches, m)
				open = &g.res.Matches[len(g.res.Matches)-1]
				before = before[:0]
				continue
			case open != nil && len(open.After) < g.context:
				open.After = append(open.After, line)
				g.bytes += len(line)
				if len(open.After) == g.context {
					open = nil
				}
				continue
			}
			open = nil
			if g.context > 0 {
				if len(before) == g.context {
					before = before[1:]
				}
				before = append(before, line)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func hasGlob(s string) bool { return strings.ContainsAny(s, "*?[") }

// grepFiles lists what a grep location covers: one file, every file under a
// directory (symlinked directories are not followed), or the files matching
// a glob in the last path element. Subdirectories that can't be read are
// returned as skipped instead of failing the search.
func grepFiles(t target) (files, skipped []string, err error) {
	if base := t.fs.Base(t.path); hasGlob(base) {
		dir := t.fs.Dir(t.path)
		if _, err := path.Match(base, ""); err != nil {
			return nil, nil, fmt.Errorf("bad pattern %q: %w", base, err)
		}
		entries, err := t.fs.ReadDir(dir)
		if err != nil {
			return nil, nil, err
		}
		vfs.Sort(entries, vfs.SortName)
		for _, e := range entries {
			if ok, _ := path.Match(base, e.Name); ok && !e.IsDir {
				files = append(files, t.fs.Join(dir, e.Name))
			}
		}
		if len(files) == 0 {
			return nil, nil, fmt.Errorf("no files match %s", t.display())
		}
		return files, nil, nil
	}
	e, err := t.fs.Stat(t.path)
	if err != nil {
		return nil, nil, err
	}
	if !e.IsDir {
		return []string{t.path}, nil, nil
	}
	var walk func(dir string) error
	walk = func(dir string) error {
		entries, err := t.fs.ReadDir(dir)
		if err != nil {
			if dir == t.path {
				return err
			}
			skipped = append(skipped, fmt.Sprintf("%s/ (%v)", dir, err))
			return nil
		}
		vfs.Sort(entries, vfs.SortName)
		for _, e := range entries {
			p := t.fs.Join(dir, e.Name)
			switch {
			case e.IsDir && e.Link == "":
				if err := walk(p); err != nil {
					return err
				}
			case !e.IsDir && !e.Broken:
				files = append(files, p)
			}
		}
		return nil
	}
	if err := walk(t.path); err != nil {
		return nil, nil, err
	}
	sort.Strings(files)
	return files, skipped, nil
}

func (a *app) fileGrepCmd() *cobra.Command {
	var asJSON, extended, ignoreCase bool
	var maxMatches, context, maxBytes int
	cmd := &cobra.Command{
		Use:   "grep <location> <pattern>",
		Short: "Search a file, a directory or a glob for a text (also .gz)",
		Long: `Print the lines that contain pattern. The pattern is plain text; with -E it is
a regular expression (Go syntax, like grep -E). The location is a file, a
directory (searched recursively, binary files skipped) or a glob in its last
part, such as acme:/var/log/nginx/access.log*. Gzip-compressed files are
unpacked.

Output is "line:text" for one file and "path:line:text" otherwise; context
lines use "-" instead of ":". The search stops after --max matches (default
1000) or --max-bytes of output. Exit status: 0 with matches, 1 without,
2 on an error. Reading never needs --allow-production.`,
		Example: `  haven file grep acme:storage/logs/laravel.log 'production.ERROR' --max 50
  haven file grep acme:/var/log/nginx/ -E ' 50[0-9] ' --context 2
  haven file grep acme:'/var/log/nginx/access.log*' -i 'wp-login' --json`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: a.completeLocations,
		// "no matches" must stay quiet; other errors still reach fang's handler.
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			err := a.runGrep(cmd, args[0], args[1], extended, ignoreCase, maxMatches, context, maxBytes, asJSON)
			var ee *exitError
			if err != nil && !errors.As(err, &ee) {
				err = &exitError{code: 2, err: err}
			}
			return err
		},
	}
	cmd.Flags().BoolVarP(&extended, "extended-regexp", "E", false, "pattern is a regular expression")
	cmd.Flags().BoolVarP(&ignoreCase, "ignore-case", "i", false, "ignore case")
	cmd.Flags().IntVarP(&maxMatches, "max", "m", defaultGrepMax, "stop after this many matches")
	cmd.Flags().IntVarP(&context, "context", "C", 0, "lines of context around each match")
	cmd.Flags().IntVar(&maxBytes, "max-bytes", defaultMaxRead, "stop after this many bytes of output")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON (matches with path, line, text and context)")
	return cmd
}

func (a *app) runGrep(cmd *cobra.Command, loc, pattern string, extended, ignoreCase bool, maxMatches, context, maxBytes int, asJSON bool) error {
	switch {
	case pattern == "":
		return errors.New("the pattern is empty")
	case maxMatches < 1 || maxBytes < 1:
		return errors.New("--max and --max-bytes must be positive")
	case context < 0:
		return errors.New("--context must not be negative")
	}
	expr := pattern
	if !extended {
		expr = regexp.QuoteMeta(pattern)
	}
	if ignoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return fmt.Errorf("bad regular expression: %w", err)
	}

	conns := a.fileConns(cmd.Context(), false, false)
	defer conns.close()
	t, err := conns.target(parseLocation(loc))
	if err != nil {
		return err
	}
	files, skipped, err := grepFiles(t)
	if err != nil {
		return err
	}
	g := &grepper{re: re, context: context, max: maxMatches, maxBytes: maxBytes}
	g.res = grepResult{Location: t.display(), Matches: []grepMatch{}, Skipped: skipped}
	if t.host != nil {
		g.res.Host = t.host.Name
	}
	single := len(files) == 1 && !hasGlob(t.fs.Base(t.path))
	for _, p := range files {
		if g.full() {
			break
		}
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		f, err := t.fs.Open(p)
		if err != nil {
			if single {
				return err
			}
			g.res.Skipped = append(g.res.Skipped, fmt.Sprintf("%s (%v)", p, err))
			continue
		}
		err = g.search(p, f)
		f.Close()
		if err != nil {
			if single {
				return fmt.Errorf("%s: %w", t.display(), err)
			}
			g.res.Skipped = append(g.res.Skipped, fmt.Sprintf("%s (%v)", p, err))
		}
	}

	out := cmd.OutOrStdout()
	if asJSON {
		if err := printJSON(out, g.res); err != nil {
			return err
		}
	} else if err := printGrep(out, g.res, single, context > 0); err != nil {
		return err
	}
	if n := len(g.res.Skipped); n > 0 && !single && !asJSON {
		fmt.Fprintf(cmd.ErrOrStderr(), "haven: skipped %s that could not be searched (binary or unreadable; --json lists them)\n", plural(n, "file"))
	}
	if g.res.Truncated {
		fmt.Fprintf(cmd.ErrOrStderr(), "haven: stopped after %d matches; narrow the pattern or raise --max\n", len(g.res.Matches))
	}
	if single && len(g.res.Skipped) > 0 {
		return fmt.Errorf("%s is a binary file", t.display())
	}
	if len(g.res.Matches) == 0 {
		return &exitError{code: 1}
	}
	return nil
}

func printGrep(w io.Writer, res grepResult, single, separate bool) error {
	bw := bufio.NewWriter(w)
	prefix := func(p string, n int, sep string) string {
		if single {
			return fmt.Sprintf("%d%s", n, sep)
		}
		return fmt.Sprintf("%s%s%d%s", p, sep, n, sep)
	}
	lastPath, lastLine := "", 0
	for i, m := range res.Matches {
		first := m.Line - len(m.Before)
		if separate && i > 0 && (m.Path != lastPath || first > lastLine+1) {
			bw.WriteString("--\n")
		}
		for j, l := range m.Before {
			fmt.Fprintf(bw, "%s%s\n", prefix(m.Path, first+j, "-"), l)
		}
		fmt.Fprintf(bw, "%s%s\n", prefix(m.Path, m.Line, ":"), m.Text)
		for j, l := range m.After {
			fmt.Fprintf(bw, "%s%s\n", prefix(m.Path, m.Line+1+j, "-"), l)
		}
		lastPath, lastLine = m.Path, m.Line+len(m.After)
	}
	return bw.Flush()
}
