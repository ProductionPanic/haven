// Package project reads and writes .haven files, which link a project
// directory to the servers it runs on.
//
// The file is meant to be committed, so it can come from someone else: it
// only names logins, and callers must look those up in the user's own
// database (see Match) instead of connecting to them directly.
package project

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/ProductionPanic/haven/v2/internal/store"
	"github.com/ProductionPanic/haven/v2/internal/tui/theme"
)

// FileName is the name of the file that links a project to its servers.
const FileName = ".haven"

// ErrNotFound is returned by Find when no directory up to the root has a
// .haven file.
var ErrNotFound = errors.New(`no .haven file in this directory or above it; create one with "haven link"`)

// Link is one named server of a project.
type Link struct {
	Name        string
	User        string // "" when the file gives only a hostname
	Hostname    string
	Port        int    // 0 means 22
	Path        string // project directory on the server; "" means the host's own
	Environment string // as written in the file; see Env
}

// File is a parsed .haven file.
type File struct {
	Path  string
	Links []Link // in file order
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// ValidName reports whether name can be used for a link. Names are limited
// to what needs no quoting in TOML or in a shell.
func ValidName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%q is not a valid link name; use letters, digits, - and _", name)
	}
	return nil
}

// Find returns the path of the .haven file in dir or the nearest directory
// above it.
func Find(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		p := filepath.Join(dir, FileName)
		info, err := os.Stat(p)
		switch {
		case err == nil && info.Mode().IsRegular():
			return p, nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNotFound
		}
		dir = parent
	}
}

// Load reads the .haven file at p.
func Load(p string) (File, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return File{}, err
	}
	links, _, err := parse(string(data))
	if err != nil {
		return File{}, fmt.Errorf("%s: %w", p, err)
	}
	return File{Path: p, Links: links}, nil
}

// Get returns the link called name.
func (f File) Get(name string) (Link, bool) {
	for _, l := range f.Links {
		if l.Name == name {
			return l, true
		}
	}
	return Link{}, false
}

func parse(text string) ([]Link, map[string]any, error) {
	raw := map[string]any{}
	meta, err := toml.Decode(text, &raw)
	if err != nil {
		return nil, nil, err
	}
	var links []Link
	seen := map[string]bool{}
	for _, key := range meta.Keys() {
		name := key[0]
		if seen[name] {
			continue
		}
		seen[name] = true
		// Top-level values that aren't tables are left for later versions.
		table, ok := raw[name].(map[string]any)
		if !ok {
			continue
		}
		l, err := parseLink(name, table)
		if err != nil {
			return nil, nil, err
		}
		links = append(links, l)
	}
	return links, raw, nil
}

func parseLink(name string, table map[string]any) (Link, error) {
	if err := ValidName(name); err != nil {
		return Link{}, err
	}
	var host, dir, env string
	for key, dst := range map[string]*string{"host": &host, "path": &dir, "environment": &env} {
		v, ok := table[key]
		if !ok {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return Link{}, fmt.Errorf("[%s]: %s must be a string", name, key)
		}
		if strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return Link{}, fmt.Errorf("[%s]: %s has a control character", name, key)
		}
		*dst = strings.TrimSpace(s)
	}
	if host == "" {
		return Link{}, fmt.Errorf(`[%s]: host is missing; it should look like host = "user@server.example"`, name)
	}
	l := Link{Name: name, Path: dir, Environment: env}
	var err error
	if l.User, l.Hostname, l.Port, err = parseHost(host); err != nil {
		return Link{}, fmt.Errorf("[%s]: %w", name, err)
	}
	return l, nil
}

// parseHost splits "user@host:port"; the user and port are optional and an
// IPv6 address with a port needs brackets.
func parseHost(s string) (user, host string, port int, err error) {
	bad := fmt.Errorf("host %q should look like user@server.example or user@server.example:2222", s)
	host = s
	if i := strings.LastIndex(s, "@"); i >= 0 {
		user, host = s[:i], s[i+1:]
		if user == "" {
			return "", "", 0, bad
		}
	}
	if strings.HasPrefix(host, "[") || strings.Count(host, ":") == 1 {
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		} else {
			h, p, splitErr := net.SplitHostPort(host)
			n, convErr := strconv.Atoi(p)
			if splitErr != nil || convErr != nil || n < 1 || n > 65535 {
				return "", "", 0, bad
			}
			host, port = h, n
		}
	}
	if host == "" || strings.ContainsFunc(s, unicode.IsSpace) {
		return "", "", 0, bad
	}
	return user, host, port, nil
}

// Host returns the login the way it is written in the file.
func (l Link) Host() string {
	host := l.Hostname
	switch {
	case normalPort(l.Port) != 22:
		host = net.JoinHostPort(host, strconv.Itoa(l.Port))
	case strings.Contains(host, ":"):
		host = "[" + host + "]"
	}
	if l.User != "" {
		host = l.User + "@" + host
	}
	return host
}

func normalPort(p int) int {
	if p == 0 {
		return 22
	}
	return p
}

// Env returns the environment the link claims: the one in the file, or
// else the one its name says ("production-worker" is production). It is ""
// when neither says anything.
func (l Link) Env() string {
	if l.Environment != "" {
		return l.Environment
	}
	return NameEnv(l.Name)
}

// NameEnv returns the environment a link name says by itself, or "".
func NameEnv(name string) string {
	for part := range strings.FieldsFuncSeq(name, func(r rune) bool { return r == '-' || r == '_' }) {
		if env := normalEnv(part); env == "production" || env == "staging" || env == "development" {
			return env
		}
	}
	return ""
}

func normalEnv(env string) string {
	env = strings.ToLower(env)
	switch {
	case theme.IsProduction(env):
		return "production"
	case env == "dev":
		return "development"
	}
	return env
}

// SameEnv reports whether two environment names mean the same.
func SameEnv(a, b string) bool { return normalEnv(a) == normalEnv(b) }

// Production reports whether the link must be treated as production on h.
// Any source saying so is enough: the file can add protection to a host
// but never take away what the user's own database says.
func (l Link) Production(h store.Host) bool {
	return theme.IsProduction(h.Environment) ||
		theme.IsProduction(l.Environment) ||
		NameEnv(l.Name) == "production"
}

// Dir returns the project's directory on h, or "" for the login directory.
func (l Link) Dir(h store.Host) string {
	if l.Path != "" {
		return l.Path
	}
	return h.RemotePath
}

// NoHostError says that the user's database has no host for a link.
type NoHostError struct{ Link Link }

func (e *NoHostError) Error() string {
	return fmt.Sprintf("[%s]: haven has no host for %s", e.Link.Name, e.Link.Host())
}

// AmbiguousError says that several hosts have a link's login and its path
// doesn't pick one of them.
type AmbiguousError struct {
	Link  Link
	Hosts []store.Host
}

func (e *AmbiguousError) Error() string {
	names := make([]string, len(e.Hosts))
	for i, h := range e.Hosts {
		names[i] = fmt.Sprintf("%s (%s)", h.Name, orNone(h.RemotePath))
	}
	return fmt.Sprintf("[%s]: several hosts use %s: %s; set path to the remote path of one of them",
		e.Link.Name, e.Link.Host(), strings.Join(names, ", "))
}

func orNone(s string) string {
	if s == "" {
		return "no remote path"
	}
	return s
}

// Match finds the host in hosts that l stands for: the same user, hostname
// and port, and when several have those, the one with the same remote path.
func (l Link) Match(hosts []store.Host) (store.Host, error) {
	var login, samePath []store.Host
	for _, h := range hosts {
		if h.User != l.User || !strings.EqualFold(h.Hostname, l.Hostname) || normalPort(h.Port) != normalPort(l.Port) {
			continue
		}
		login = append(login, h)
		if cleanPath(h.RemotePath) == cleanPath(l.Path) {
			samePath = append(samePath, h)
		}
	}
	switch {
	case len(login) == 0:
		return store.Host{}, &NoHostError{Link: l}
	case len(login) == 1:
		return login[0], nil
	case len(samePath) == 1:
		return samePath[0], nil
	}
	return store.Host{}, &AmbiguousError{Link: l, Hosts: login}
}

func cleanPath(p string) string {
	if p == "" {
		return ""
	}
	return path.Clean(p)
}

// Save adds l to the .haven file at p, or replaces the link with that name,
// creating the file when needed. Everything else in the file stays as it
// is, including comments and keys haven doesn't know.
func Save(p string, l Link) error {
	if err := ValidName(l.Name); err != nil {
		return err
	}
	data, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	text, err := set(string(data), l)
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return os.WriteFile(p, []byte(text), 0o644)
}

// set returns text with l in it. It edits lines rather than re-encoding the
// file, then parses the result to be sure that only l changed.
func set(text string, l Link) (string, error) {
	_, want, err := parse(text)
	if err != nil {
		return "", err
	}
	table, exists := want[l.Name].(map[string]any)
	if table == nil {
		table = map[string]any{}
	}
	var fields []string
	for _, kv := range [][2]string{{"host", l.Host()}, {"path", l.Path}, {"environment", l.Environment}} {
		if kv[1] == "" {
			delete(table, kv[0])
			continue
		}
		table[kv[0]] = kv[1]
		fields = append(fields, kv[0]+" = "+quote(kv[1]))
	}
	want[l.Name] = table

	var out string
	if exists {
		out = replaceTable(text, l.Name, fields)
	} else {
		out = text
		if out != "" {
			out = strings.TrimRight(out, "\r\n") + "\n\n"
		}
		out += "[" + l.Name + "]\n" + strings.Join(fields, "\n") + "\n"
	}
	if _, got, err := parse(out); err != nil || !reflect.DeepEqual(got, want) {
		return "", fmt.Errorf("can't change [%s] without touching the rest of the file; edit it by hand", l.Name)
	}
	return out, nil
}

var fieldRE = regexp.MustCompile(`^\s*(host|path|environment)\s*=`)

// replaceTable puts fields right under the [name] header and drops the old
// lines for them.
func replaceTable(text, name string, fields []string) string {
	header := regexp.MustCompile(`^\s*\[\s*["']?` + regexp.QuoteMeta(name) + `["']?\s*\]\s*(#.*)?$`)
	var out []string
	inside := false
	for _, line := range strings.Split(text, "\n") {
		switch {
		case header.MatchString(line):
			inside = true
			out = append(append(out, line), fields...)
			continue
		case strings.HasPrefix(strings.TrimSpace(line), "["):
			inside = false
		}
		if inside && fieldRE.MatchString(line) {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
