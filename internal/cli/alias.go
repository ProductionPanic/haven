package cli

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ProductionPanic/haven/v2/internal/project"
	"github.com/ProductionPanic/haven/v2/internal/store"
	"github.com/ProductionPanic/haven/v2/internal/tui/theme"
)

// An alias is "@name": the link called name in the current project's .haven
// file. It never falls back to a normal host search.
const aliasPrefix = "@"

func isAlias(query string) bool {
	return strings.HasPrefix(strings.TrimSpace(query), aliasPrefix)
}

// resolveAlias returns the host an alias stands for, as this project uses
// it: RemotePath is the project's directory, and Environment is production
// when the .haven file says so. The result must not be saved.
func (a *app) resolveAlias(ctx context.Context, query string) (store.Host, error) {
	query = strings.TrimSpace(query)
	file, err := projectFile()
	if err != nil {
		return store.Host{}, fmt.Errorf("%s: %w", query, err)
	}
	l, ok := file.Get(strings.TrimPrefix(query, aliasPrefix))
	if !ok {
		names := make([]string, len(file.Links))
		for i, l := range file.Links {
			names[i] = aliasPrefix + l.Name
		}
		known := "it has no links"
		if len(names) > 0 {
			known = "it has " + strings.Join(names, ", ")
		}
		return store.Host{}, fmt.Errorf("no link %s in %s; %s", query, file.Path, known)
	}
	hosts, err := a.store.List(ctx, "")
	if err != nil {
		return store.Host{}, err
	}
	h, err := l.Match(hosts)
	if err != nil {
		return store.Host{}, linkError(err)
	}
	return asLinked(h, l), nil
}

// asLinked returns h the way the project sees it.
func asLinked(h store.Host, l project.Link) store.Host {
	h.RemotePath = l.Dir(h)
	if l.Production(h) && !theme.IsProduction(h.Environment) {
		h.Environment = "production"
	}
	return h
}

// rejectAlias is for commands that work on haven's own host list, where an
// alias would otherwise be taken for a search.
func rejectAlias(query string) error {
	if isAlias(query) {
		return fmt.Errorf("%s: @names only work with haven ssh, get, exec, file and cp; use the host's name here (see \"haven servers --here\")", strings.TrimSpace(query))
	}
	return nil
}

// aliasPath makes a relative path in an alias location start in the
// project's directory instead of the login directory.
func aliasPath(h store.Host, p string) string {
	if h.RemotePath == "" || strings.HasPrefix(p, "/") || p == "~" || strings.HasPrefix(p, "~/") {
		return p
	}
	return path.Join(h.RemotePath, p)
}

// completeTargets completes host names and the project's aliases.
func (a *app) completeTargets(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	var out []cobra.Completion
	if toComplete == "" || isAlias(toComplete) {
		if file, err := projectFile(); err == nil {
			for _, l := range file.Links {
				if name := aliasPrefix + l.Name; strings.HasPrefix(name, toComplete) {
					out = append(out, cobra.CompletionWithDesc(name, describe(l)))
				}
			}
		}
	}
	hosts, dir := a.completeHosts(cmd, args, toComplete)
	return append(out, hosts...), dir
}
