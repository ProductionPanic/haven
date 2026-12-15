// Package sshx builds ssh invocations for stored hosts.
package sshx

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/ProductionPanic/haven/v2/internal/store"
)

// Options returns the ssh options for h (port, identity, jump host and
// extra args), without the destination.
func Options(h store.Host) ([]string, error) {
	var args []string
	if h.Port != 0 && h.Port != 22 {
		args = append(args, "-p", strconv.Itoa(h.Port))
	}
	if h.IdentityFile != "" {
		args = append(args, "-i", h.IdentityFile)
	}
	if h.JumpHost != "" {
		args = append(args, "-J", h.JumpHost)
	}
	extra, err := SplitArgs(h.ExtraArgs)
	if err != nil {
		return nil, fmt.Errorf("extra args for %s: %w", h.Name, err)
	}
	return append(args, extra...), nil
}

// ConnectArgs returns the full argv (excluding "ssh" itself) for an
// interactive login. If the host has a remote path, the session starts in it.
func ConnectArgs(h store.Host) ([]string, error) {
	args, err := Options(h)
	if err != nil {
		return nil, err
	}
	if h.RemotePath == "" {
		return append(args, h.Target()), nil
	}
	remote := "cd " + Quote(h.RemotePath) + ` && exec "$SHELL" -l`
	return append(append([]string{"-t"}, args...), h.Target(), remote), nil
}

// Quote quotes s for a POSIX shell. A leading "~/" is left unquoted so the
// remote shell still expands it.
func Quote(s string) string {
	if s == "~" {
		return s
	}
	if rest, ok := strings.CutPrefix(s, "~/"); ok {
		return "~/" + Quote(rest)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("/._-+:@%,=", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SplitArgs splits a string into arguments using POSIX-shell-like rules for
// whitespace, single quotes, double quotes and backslashes.
func SplitArgs(s string) ([]string, error) {
	var (
		args    []string
		cur     strings.Builder
		inArg   bool
		quote   rune
		escaped bool
	)
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped, inArg = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inArg = r, true
		case unicode.IsSpace(r):
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteRune(r)
			inArg = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated %c quote", quote)
	}
	if escaped {
		return nil, fmt.Errorf("trailing backslash")
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args, nil
}

// nvmInit loads nvm when it is installed. nvm usually hooks into .bashrc,
// which a non-interactive shell skips, so a login shell alone has no node.
const nvmInit = `nvm_sh="${NVM_DIR:-$HOME/.nvm}/nvm.sh"; if [ -s "$nvm_sh" ]; then . "$nvm_sh" >/dev/null 2>&1; fi; unset nvm_sh`

// RunScript is the bash script RunArgs runs: load nvm, cd to dir (when not
// empty) and run command.
func RunScript(dir, command string) string {
	script := nvmInit + "\n"
	if dir != "" {
		script += "cd " + Quote(dir) + " || exit 1\n"
	}
	return script + command
}

// RunArgs returns the ssh argv (excluding "ssh") that runs command on h
// without a terminal, through a bash login shell in dir. BatchMode keeps
// ssh from prompting, so auth must come from keys or an agent.
func RunArgs(h store.Host, dir, command string) ([]string, error) {
	opts, err := Options(h)
	if err != nil {
		return nil, err
	}
	args := append([]string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}, opts...)
	return append(args, h.Target(), "bash -lc "+Quote(RunScript(dir, command))), nil
}
