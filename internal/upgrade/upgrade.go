// Package upgrade finds out how haven was installed and what the newest
// release is, so "haven upgrade" can run the matching upgrade command.
package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const (
	// ModulePath is haven's module; a new major version gets a new path.
	ModulePath = "github.com/ProductionPanic/haven/v2"
	// CmdPath is the package "go install" builds.
	CmdPath = ModulePath + "/cmd/haven"
	// Cask is the Homebrew cask haven is published as.
	Cask = "productionpanic/tap/haven"
	// API is GitHub's endpoint for the newest (non-pre-release) release.
	API = "https://api.github.com/repos/ProductionPanic/haven/releases/latest"
	// ReleasesPage is where release downloads live.
	ReleasesPage = "https://github.com/ProductionPanic/haven/releases/latest"
)

// Ways haven can be installed.
const (
	Homebrew  = "homebrew"
	GoInstall = "go"
	Source    = "source"   // built from a checkout
	Download  = "download" // a binary from the releases page, or unknown
)

// Install describes the running binary.
type Install struct {
	Kind    string   `json:"install"`
	Exe     string   `json:"executable"`
	Version string   `json:"current"`
	Command []string `json:"command,omitempty"` // what upgrades it, when haven can run it
}

// Detect works out how the binary at exe (symlinks resolved) was installed
// from its path and build info.
func Detect(exe string, bi *debug.BuildInfo) Install {
	in := Install{Kind: Download, Exe: exe, Version: "(devel)"}
	if bi != nil && bi.Main.Version != "" {
		in.Version = bi.Main.Version
	}
	slash := filepath.ToSlash(exe)
	switch {
	case strings.Contains(slash, "/Caskroom/haven/"):
		in.Kind, in.Command = Homebrew, []string{"brew", "upgrade", "--cask", Cask}
	case strings.Contains(slash, "/Cellar/haven/"):
		in.Kind, in.Command = Homebrew, []string{"brew", "upgrade", "haven"}
	case !semver.IsValid(in.Version) || strings.Contains(in.Version, "+dirty"):
		// "(devel)", or local changes: a build from a checkout.
		in.Kind = Source
	case bi != nil && bi.Main.Sum != "" && bi.Path == CmdPath:
		// Only modules fetched through the Go proxy/module cache have a
		// checksum; a "go install ./cmd/haven" in a checkout has none.
		in.Kind, in.Command = GoInstall, []string{"go", "install", CmdPath + "@latest"}
	case bi != nil && bi.Main.Sum == "" && strings.Contains(in.Version, "-0."):
		// A pseudo-version without checksum: built from a checkout between tags.
		in.Kind = Source
	}
	return in
}

// Release is the newest published release.
type Release struct {
	Version string `json:"tag_name"`
	URL     string `json:"html_url"`
}

// Latest asks the GitHub API for the newest release. Nothing about the
// user is sent; the User-Agent only names haven and its version.
func Latest(ctx context.Context, client *http.Client, url, current string) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "haven/"+current)
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("checking for a new version: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return Release{}, errors.New("checking for a new version: GitHub's rate limit was hit; try again in a while")
	case resp.StatusCode != http.StatusOK:
		return Release{}, fmt.Errorf("checking for a new version: GitHub answered %s", resp.Status)
	}
	var r Release
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return Release{}, fmt.Errorf("checking for a new version: %w", err)
	}
	if !semver.IsValid(r.Version) {
		return Release{}, fmt.Errorf("checking for a new version: unexpected tag %q", r.Version)
	}
	return r, nil
}

// Newer reports whether latest is a newer version than current.
func Newer(current, latest string) bool {
	if !semver.IsValid(current) {
		return false
	}
	return semver.Compare(semver.Canonical(latest), semver.Canonical(current)) > 0
}

// NewMajor reports whether latest has another major version than current,
// which "go install" can only reach through a new module path.
func NewMajor(current, latest string) bool {
	return semver.IsValid(current) && semver.Major(latest) != semver.Major(current)
}

// MajorCommand is the go install command for latest's major version.
func MajorCommand(latest string) []string {
	path := strings.TrimSuffix(ModulePath, "/v2")
	if m := semver.Major(latest); m != "v0" && m != "v1" {
		path += "/" + m
	}
	return []string{"go", "install", path + "/cmd/haven@latest"}
}
