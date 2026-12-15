// Package hostkey explains host key failures and replaces a known host key
// on purpose. It asks ssh itself (ssh -G) which known_hosts files and which
// name it uses for a host, so the answer matches what ssh does, then
// compares what the server offers (ssh-keyscan) with those files.
package hostkey

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Runner runs a program and returns its stdout. Tests replace it.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Exec runs the real program, with a timeout.
func Exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return out, fmt.Errorf("%s: %s", name, msg)
		}
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// Failure reports whether an ssh error message is about the host key.
func Failure(msg string) bool {
	for _, s := range []string{
		"Host key verification failed",
		"REMOTE HOST IDENTIFICATION HAS CHANGED",
		"host key is known",
		"Host key for",
		"No matching host key",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// Config is the part of ssh's effective configuration that decides the
// host key check.
type Config struct {
	Hostname   string   `json:"hostname"`
	Port       int      `json:"port"`
	Alias      string   `json:"host_key_alias,omitempty"`
	Files      []string `json:"known_hosts_files"` // user files first
	UserFiles  int      `json:"-"`                 // how many of Files are user files
	Hash       bool     `json:"-"`
	ProxyJump  string   `json:"proxy_jump,omitempty"`
	ProxyCmd   bool     `json:"-"`
	Strictness string   `json:"strict_host_key_checking"`
}

// LookupName is the name ssh looks up in known_hosts: the HostKeyAlias or
// the hostname, as [name]:port for a port other than 22.
func (c Config) LookupName() string {
	name := c.Hostname
	if c.Alias != "" {
		name = c.Alias
	}
	return knownhosts.Normalize(net.JoinHostPort(name, strconv.Itoa(c.Port)))
}

// Resolve asks ssh for its effective configuration for target with opts.
func Resolve(ctx context.Context, run Runner, opts []string, target string) (Config, error) {
	out, err := run(ctx, "ssh", append(append([]string{"-G"}, opts...), target)...)
	if err != nil {
		return Config{}, err
	}
	home, _ := os.UserHomeDir()
	expand := func(p string) string {
		if p == "~" || strings.HasPrefix(p, "~/") {
			return filepath.Join(home, p[1:])
		}
		return p
	}
	c := Config{Port: 22}
	var global []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		key, val, _ := strings.Cut(sc.Text(), " ")
		switch strings.ToLower(key) {
		case "hostname":
			c.Hostname = val
		case "port":
			if p, err := strconv.Atoi(val); err == nil {
				c.Port = p
			}
		case "hostkeyalias":
			if val != "none" {
				c.Alias = val
			}
		case "userknownhostsfile":
			for _, f := range strings.Fields(val) {
				c.Files = append(c.Files, expand(f))
			}
		case "globalknownhostsfile":
			for _, f := range strings.Fields(val) {
				global = append(global, expand(f))
			}
		case "hashknownhosts":
			c.Hash = val == "yes"
		case "proxyjump":
			if val != "none" {
				c.ProxyJump = val
			}
		case "proxycommand":
			c.ProxyCmd = val != "none"
		case "stricthostkeychecking":
			c.Strictness = val
		}
	}
	if c.Hostname == "" {
		return c, errors.New("ssh -G printed no hostname")
	}
	c.UserFiles = len(c.Files)
	c.Files = append(c.Files, global...)
	return c, nil
}

// Key is a host key the server offers.
type Key struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	pub         ssh.PublicKey
}

// KnownKey is a key in a known_hosts file for the host.
type KnownKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	File        string `json:"file"`
	Line        int    `json:"line"`
}

// Location is "file:line".
func (k KnownKey) Location() string { return fmt.Sprintf("%s:%d", k.File, k.Line) }

// Scan asks the server for its host keys with ssh-keyscan.
func Scan(ctx context.Context, run Runner, c Config) ([]Key, error) {
	out, err := run(ctx, "ssh-keyscan", "-T", "5", "-p", strconv.Itoa(c.Port), c.Hostname)
	if err != nil && len(out) == 0 {
		return nil, err
	}
	var keys []Key
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		_, rest, ok := strings.Cut(line, " ") // drop the host field
		if !ok {
			continue
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(rest))
		if err != nil {
			continue
		}
		fp := ssh.FingerprintSHA256(pub)
		if seen[fp] {
			continue
		}
		seen[fp] = true
		keys = append(keys, Key{Type: pub.Type(), Fingerprint: fp, pub: pub})
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("ssh-keyscan got no host keys from %s port %d", c.Hostname, c.Port)
	}
	return keys, nil
}

// Status values of a Report.
const (
	StatusOK      = "ok"      // a key the server offers is in known_hosts
	StatusUnknown = "unknown" // known_hosts has no key for the host
	StatusChanged = "changed" // known_hosts has keys for the host, none match
	StatusRevoked = "revoked" // the server's key is marked @revoked
	StatusError   = "error"   // the comparison could not be made
)

// Report compares the server's host keys with known_hosts.
type Report struct {
	Status     string     `json:"status"`
	LookupName string     `json:"lookup_name"` // the known_hosts name ssh looks up
	Config     Config     `json:"ssh_config"`
	Server     []Key      `json:"server_keys"`
	Known      []KnownKey `json:"known_keys"`
	Error      string     `json:"error,omitempty"`
	Command    string     `json:"ssh_command,omitempty"`
}

type addr string

func (a addr) Network() string { return "tcp" }
func (a addr) String() string  { return string(a) }

// existing keeps the files that exist; knownhosts.New fails on a missing one.
func existing(files []string) []string {
	var out []string
	for _, f := range files {
		if _, err := os.Stat(f); err == nil {
			out = append(out, f)
		}
	}
	return out
}

// Compare checks keys against c's known_hosts files.
func Compare(c Config, keys []Key) (status string, known []KnownKey, err error) {
	files := existing(c.Files)
	if len(files) == 0 {
		return StatusUnknown, nil, nil
	}
	cb, err := knownhosts.New(files...)
	if err != nil {
		return StatusError, nil, err
	}
	name := c.Hostname
	if c.Alias != "" {
		name = c.Alias
	}
	a := addr(net.JoinHostPort(name, strconv.Itoa(c.Port)))

	// A throwaway key never matches, so the error lists every known key.
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	probe, _ := ssh.NewSignerFromKey(priv)
	var ke *knownhosts.KeyError
	if err := cb(string(a), a, probe.PublicKey()); errors.As(err, &ke) {
		for _, w := range ke.Want {
			known = append(known, KnownKey{Type: w.Key.Type(), Fingerprint: ssh.FingerprintSHA256(w.Key), File: w.Filename, Line: w.Line})
		}
	}
	for _, k := range keys {
		var re *knownhosts.RevokedError
		switch err := cb(string(a), a, k.pub); {
		case err == nil:
			return StatusOK, known, nil
		case errors.As(err, &re):
			return StatusRevoked, known, nil
		}
	}
	if len(known) == 0 {
		return StatusUnknown, nil, nil
	}
	return StatusChanged, known, nil
}

// Diagnose resolves, scans and compares. Problems end up in the report.
func Diagnose(ctx context.Context, run Runner, opts []string, target string) Report {
	r := Report{Status: StatusError, Command: "ssh " + strings.Join(append(append([]string{}, opts...), target), " ")}
	c, err := Resolve(ctx, run, opts, target)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	r.Config, r.LookupName = c, c.LookupName()
	if c.ProxyJump != "" || c.ProxyCmd {
		r.Error = "the host is reached through a jump host or proxy, which ssh-keyscan can't do; compare by hand"
		r.Status, r.Known, _ = statusOnly(c)
		return r
	}
	keys, err := Scan(ctx, run, c)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	r.Server = keys
	status, known, err := Compare(c, keys)
	r.Status, r.Known = status, known
	if err != nil {
		r.Error = err.Error()
	}
	return r
}

// statusOnly lists the known keys without a scan.
func statusOnly(c Config) (string, []KnownKey, error) {
	_, known, err := Compare(c, nil)
	return StatusError, known, err
}

// Trust makes fingerprint the only known key for the host: it removes the
// host's other keys from the user's known_hosts files (keeping a .old
// copy) and adds the server key with that fingerprint. It refuses when the
// server doesn't offer that fingerprint right now. changed is false when
// the key was already trusted and nothing was written.
func Trust(r Report, fingerprint string) (k KnownKey, changed bool, err error) {
	if !strings.HasPrefix(fingerprint, "SHA256:") {
		fingerprint = "SHA256:" + fingerprint
	}
	k, err = trust(r, fingerprint)
	return k, err == nil && !(r.Status == StatusOK && known(r, fingerprint)), err
}

func known(r Report, fingerprint string) bool {
	for _, k := range r.Known {
		if k.Fingerprint == fingerprint {
			return true
		}
	}
	return false
}

func trust(r Report, fingerprint string) (KnownKey, error) {
	var key *Key
	for i := range r.Server {
		if r.Server[i].Fingerprint == fingerprint {
			key = &r.Server[i]
		}
	}
	if key == nil {
		return KnownKey{}, fmt.Errorf("the server does not offer a key with fingerprint %s right now; nothing changed", fingerprint)
	}
	if r.Status == StatusOK && known(r, fingerprint) {
		for _, k := range r.Known {
			if k.Fingerprint == fingerprint {
				return k, nil
			}
		}
	}
	c := r.Config
	if c.UserFiles == 0 {
		return KnownKey{}, errors.New("ssh uses no user known_hosts file; nothing changed")
	}
	user := map[string]bool{}
	for _, f := range c.Files[:c.UserFiles] {
		user[f] = true
	}
	remove := map[string][]int{}
	for _, k := range r.Known {
		if k.Fingerprint == fingerprint {
			continue
		}
		if !user[k.File] {
			return KnownKey{}, fmt.Errorf("the old key is in %s, which haven doesn't change; remove line %d there yourself", k.File, k.Line)
		}
		remove[k.File] = append(remove[k.File], k.Line)
	}
	for f, lines := range remove {
		if err := removeLines(f, lines); err != nil {
			return KnownKey{}, err
		}
	}

	for _, k := range r.Known {
		if k.Fingerprint == fingerprint { // already there, the others are gone now
			return k, nil
		}
	}
	file := c.Files[0]
	name := r.LookupName
	if c.Hash {
		name = knownhosts.HashHostname(name)
	}
	line := knownhosts.Line([]string{name}, key.pub) + "\n"
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return KnownKey{}, err
	}
	n, err := countLines(file)
	if err != nil {
		return KnownKey{}, err
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return KnownKey{}, err
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		return KnownKey{}, err
	}
	if err := f.Close(); err != nil {
		return KnownKey{}, err
	}
	return KnownKey{Type: key.Type, Fingerprint: key.Fingerprint, File: file, Line: n + 1}, nil
}

// countLines counts the lines of file, 0 when it doesn't exist. A missing
// final newline is added so an appended line starts on its own line.
func countLines(file string) (int, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		if err := os.WriteFile(file, append(b, '\n'), 0o600); err != nil {
			return 0, err
		}
		b = append(b, '\n')
	}
	return bytes.Count(b, []byte("\n")), nil
}

// removeLines drops the given 1-based lines from file, keeping a copy of
// the old file as file.old (like ssh-keygen -R).
func removeLines(file string, lines []int) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	drop := map[int]bool{}
	for _, l := range lines {
		drop[l] = true
	}
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".old", b, 0o600); err != nil {
		return err
	}
	var out bytes.Buffer
	for i, line := range strings.SplitAfter(string(b), "\n") {
		if !drop[i+1] {
			out.WriteString(line)
		}
	}
	tmp := file + ".haven-part"
	if err := os.WriteFile(tmp, out.Bytes(), info.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// Describe renders a report for people.
func Describe(name string, r Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "host key of %s: %s\n", name, describeStatus(r.Status))
	if r.LookupName != "" {
		fmt.Fprintf(&b, "  ssh looks up:     %s in %s\n", r.LookupName, strings.Join(r.Config.Files, ", "))
	}
	for _, k := range r.Server {
		fmt.Fprintf(&b, "  server offers:    %s %s\n", k.Type, k.Fingerprint)
	}
	for _, k := range r.Known {
		fmt.Fprintf(&b, "  known_hosts has:  %s %s (%s)\n", k.Type, k.Fingerprint, k.Location())
	}
	if r.Error != "" {
		fmt.Fprintf(&b, "  problem:          %s\n", r.Error)
	}
	if r.Command != "" {
		fmt.Fprintf(&b, "  ssh command:      %s\n", r.Command)
	}
	return b.String()
}

func describeStatus(s string) string {
	switch s {
	case StatusOK:
		return "matches known_hosts"
	case StatusUnknown:
		return "not in known_hosts yet (rerun with --accept-new to add it)"
	case StatusChanged:
		return "CHANGED: known_hosts has another key. This can mean a reinstalled server or an attack; check the fingerprint with whoever runs the server before trusting it"
	case StatusRevoked:
		return "REVOKED in known_hosts"
	}
	return "could not be compared"
}
