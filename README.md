# Haven ⚓

A safe harbour for your SSH servers: one terminal tool to find and connect to
hosts, browse and edit their files, copy files between machines and run
commands on one host or many. A single
Go binary with a fuzzy-search TUI, built on your normal `ssh`, so your
`~/.ssh/config`, keys and agent just work.

![haven host manager: browsing, filtering, grouping by server and tags](docs/demo.gif)

## Features
* **Partial matching:** `haven foo` connects instantly when exactly one host matches, and opens a fuzzy picker otherwise.
* **Frecency ranking:** hosts you use often and recently float to the top.
* **Rich host records:** port, identity file, jump host, start directory, extra ssh args, environment, tags and notes.
* **Script friendly:** the picker renders on stderr, so `ssh $(haven get foo)` only ever captures `user@host`.
* **Files without a shell:** read, tail, grep (also `.gz` logs), hash, create and edit files on a host from the command line, with JSON output for scripts and LLMs.
* **Commands on many hosts:** `haven exec --tag node -- 'nvm install 24'` runs on every tagged host, with a status table at the end.
* **Project links:** a `.haven` file in a project says which host is its production and which its staging server.
* **Production guard:** changes and commands on production hosts need `--allow-production`; reading is always allowed.
* **Host key help:** when ssh rejects a host key, `haven check` shows which key the server offers and which one known_hosts expected.
* **Self-upgrading:** `haven upgrade` updates haven through Homebrew or `go install`.
* **Shell completion** of host names, tags and flags.
* **Portable:** a single static binary (SQLite via pure Go, no cgo).

---

## Installation

### Prerequisites
* An **OpenSSH client** (`ssh` on your `$PATH`). haven never talks to servers
  itself; it runs `ssh`, so your `~/.ssh/config`, keys and agent are used as-is.
* **Go 1.26+** to build from source (older Go toolchains download 1.26 automatically).
* Optional: a [Nerd Font](https://www.nerdfonts.com) for file icons in the file manager.

### Install
With [Homebrew](https://brew.sh) (macOS and Linux):

```bash
brew install productionpanic/tap/haven
```

Or download a binary for your platform from the
[releases page](https://github.com/ProductionPanic/haven/releases), or build it
with Go:

```bash
go install github.com/ProductionPanic/haven/v2/cmd/haven@latest
```

This installs a binary called `haven` in `$(go env GOPATH)/bin`.

### Upgrade

```bash
haven upgrade           # upgrade to the newest release
haven upgrade --check   # only report; exit status 1 when an update is available
```

`haven upgrade` asks GitHub for the newest release and upgrades with the tool
you installed haven with: `brew upgrade --cask productionpanic/tap/haven` for
Homebrew, `go install …@latest` for `go install`. It prints the command before
running it. A haven built from a checkout or downloaded from the releases page
is left alone; haven says what to do instead.

### Platforms
haven is developed on macOS and Linux and works there fully. It builds and runs
on Windows too (with the OpenSSH client that ships with Windows 10 and later),
with one difference: `ssh` runs as a child process instead of replacing haven.

---

## Usage

```
haven                      open the host manager (also: haven ui)
haven [query]              connect (unique match → ssh, otherwise a picker)
haven @staging             connect to this project's staging server, from its .haven file
haven ssh <query>          explicit connect (for hosts named like a subcommand)
haven get [query]          print user@host  (--format '{{.User}}@{{.Hostname}}:{{.Port}}', --json)
haven ls                   list hosts (--tag, --recent, --json)
haven add [name] [user@host] [flags]   add a host; without a destination an interactive form opens
haven add ssh <user@host>  add a host straight from an ssh destination, named after the user
haven edit <query> [flags] edit a host; without field flags an interactive form opens
haven rm <query>           remove a host (asks for confirmation unless --yes)
haven check [query]        check that ssh logins still work (--tag, --json; exit status 1 on failure)
haven trust <query>        show a host's keys next to known_hosts; --fingerprint replaces a changed key
haven files [query]        two-pane file manager (local ↔ host)
haven cp <src>... <dst>    copy files, e.g. haven cp ./dump.sql acme:/tmp/
haven file <verb> <loc>    list, read, tail, grep, stat, hash, create, modify and delete files, locally or on a host
haven exec <host> -- <cmd> run a command over ssh; --tag, a,b,c or --all for several hosts
haven servers [query]      list the hosts as JSON (for scripts and LLMs)
haven servers --here       only the servers linked to this project, from its .haven file
haven link [name] [query]  link this project to a host, e.g. haven link staging acme-staging
haven llm                  print a guide on using haven, written for LLMs
haven upgrade              upgrade haven to the newest release (--check only reports)
haven import <file>        import TOML or a plain-text "name | user@host" list
haven export               export as TOML or ssh_config (--format ssh-config -o ~/.ssh/config.d/haven)
haven completion zsh|bash|fish
```

When a host has a remote path, `haven` logs in and `cd`s there:
`ssh -t user@host 'cd /var/www/site && exec "$SHELL" -l'`.

### Checking connections

haven can tell you when a login stopped working (a revoked key, a removed
user, a server that is gone). A check is a real login without a terminal:
`ssh -o BatchMode=yes -o ConnectTimeout=5 user@host true`, with the host's
port, key, jump host and extra args. Up to 8 hosts are checked at once and the
last result is kept in the database.

- `haven check` checks every host (or the ones matching a query or `--tag`),
  prints a table and exits with status 1 when one fails, so it works from cron.
- `haven add` and `haven edit` try the connection after saving and warn when
  it fails. The host is saved either way; `--no-check` skips the check.
- The host manager checks every host that wasn't checked in the last 5 minutes
  in the background when it opens. The dot before each host shows the result:
  green when the login worked, red when it failed, grey when unknown or still
  running. The detail panel shows when it was checked, and `ls` has an SSH column.

### Host keys

haven uses the system `ssh`, so it reads the same `~/.ssh/config` and
known_hosts as plain `ssh`. When a check fails on the host key ("Host key
verification failed"), `haven check` explains why:

```
host key of acme: CHANGED: known_hosts has another key. …
  ssh looks up:     [acme.example.com]:2222 in ~/.ssh/known_hosts, /etc/ssh/ssh_known_hosts
  server offers:    ssh-ed25519 SHA256:7Qm3fZxK2pLw9vNc4RtYb8HsUeA1dGjo6iPqXyT0VkE
  known_hosts has:  ssh-ed25519 SHA256:Lr5WnC8eJ2uYq0TbHs7mKdXgA4fPvZ9oiN1cRwB3yQs (~/.ssh/known_hosts:12)
  ssh command:      ssh -p 2222 web@acme.example.com
```

The name ssh looks up is often the answer when haven and a plain
`ssh alias` disagree: an alias in `~/.ssh/config` may point to another
hostname or port, or set a `HostKeyAlias`, and so use another known_hosts
entry. `--json` has the same details under `host_key`.

- **A key that isn't known yet** (a new server): add `--accept-new` to
  `check`, `file`, `cp` or `exec`. Like `StrictHostKeyChecking=accept-new`,
  it adds unknown keys and never accepts a changed one.
- **A changed key** can mean a reinstalled server or someone in between.
  Check the new fingerprint with whoever runs the server, then:

  ```bash
  haven trust acme                                  # show the keys; changes nothing
  haven trust acme --fingerprint SHA256:7Qm3fZx…    # replace the old key
  ```

  `trust` refuses unless the server offers exactly that fingerprint right
  now. It removes the host's old entries from your known_hosts (keeping
  `known_hosts.old`) and never touches the system-wide files.

### Host manager

`haven` without arguments opens a full-screen manager: a filterable host
list with a detail panel (all fields, notes, last use and the exact ssh
command).

| Key | Action |
|-----|--------|
| `enter` | ssh to the host (haven exits and becomes ssh) |
| `s` | ssh and return to the manager afterwards |
| `/` | filter (typing filters live, `enter` connects to the selection) |
| `esc` | leave the filter, press again to clear it |
| `t` | cycle through tags |
| `g` | group by server |
| `a` / `e` / `d` | add / edit / delete |
| `f` | open the file manager for the host (`q` comes back) |
| `y` | copy `user@host` to the clipboard (OSC 52, works over ssh too) |
| `p` / `P` | check the ssh login of the host / of every host |
| `?` | all key bindings |

Production hosts get a red badge and an extra warning before deletion.

### File manager

`haven files acme` (or `f` in the host manager) shows your local files on
the left and the host on the right. The local side starts in your current
directory; the remote side starts in the host's remote path, or where you left
off last time on that host.

![haven file manager: copying local files to a host and viewing a remote file](docs/files.gif)

| Key | Action |
|-----|--------|
| `tab` | switch pane |
| `enter` / `⌫` | open directory or view file / go up |
| `e` | edit the file in `$EDITOR` (vim, nvim, …) |
| `n` | new file (opens it in your editor) |
| `space`, `*` | mark, mark all |
| `c` | copy marked (or selected) items to the other pane, directories recursively |
| `m` / `r` / `d` | mkdir / rename / delete (with confirmation) |
| `.` / `s` / `/` | hidden files / cycle sort / filter |
| `x` | cancel running transfers |

`enter` on a file opens a read-only viewer with syntax highlighting, line
numbers and vim-style keys (`j/k`, `ctrl+d/u`, `g/G`, `/` search with `n/N`,
`w` wrap, `e` edit, `q` close). It reads at most the first 1 MB, so peeking
at a large log is instant.

`e` edits in your own editor (`$VISUAL`, `$EDITOR`, else nvim/vim/vi/nano).
Remote files are downloaded to a temporary copy and uploaded back only if you
changed them, atomically (no half-written file on the server). If the server
copy changed while you were editing, haven asks whether to overwrite it,
keep both, or not upload (your edit is kept locally). Production hosts ask
before uploading. Binary files and files over 20 MB ask or refuse first.

Files and folders get [Nerd Font](https://www.nerdfonts.com) icons by type
(PHP, JS, images, archives, `wp-config.php`, `wp-content/`, `Dockerfile`, …).
If your terminal font isn't a Nerd Font, turn them off with
`export HAVEN_ICONS=off` to get plain markers instead.

When a file already exists you can overwrite, skip, overwrite if newer or keep
both, optionally for all remaining files. Production hosts get an extra warning.

`haven cp` uses the same engine from the command line, with `host:path` for
remote locations (relative remote paths start in the login directory):

```bash
haven cp ./dump.sql acme:/tmp/
haven cp acme:/var/www/site/wp-config.php .
haven cp --newer ./theme acme:wp-content/themes/
```

Copying to a production host needs `--allow-production`; copying from one
doesn't.

Transfers run over your normal `ssh` (same `~/.ssh/config`, keys and agent,
including 1Password's SSH agent) using the SFTP subsystem, with several files
in flight at once. Files are written as `name.haven-part` and only renamed
into place when complete, so a cancelled upload never leaves a half-written
file behind. Modification times and permissions are preserved.

The file manager connects without prompting in the terminal (`BatchMode`), so
hosts need key or agent authentication; if a host's key isn't known yet,
connect once with `haven ssh <host>` first.

### Running commands

`haven exec` runs a command on a host over ssh without a terminal, and exits
with the command's own status:

```bash
haven exec acme -- git status --short
haven exec acme -- php artisan about
haven exec --cwd /tmp acme -- 'ls -la | head'
haven exec acme -- php < import.php             # stdin is passed on
haven exec --json --timeout 5m acme -- npm ci   # exit_code, stdout, stderr, duration
```

- It runs in a bash login shell that also loads [nvm](https://github.com/nvm-sh/nvm)
  when it is installed, so `node` and `npm` work, and starts in the host's
  remote path (or the login directory; `--cwd` picks another).
- The words of the command are joined and run by bash, like `ssh host cmd`.
  haven's own flags go before the host.
- Exit status: the command's own, 124 when `--timeout` stopped it, 255 when
  ssh couldn't connect.
- A command can change anything, so production hosts need `--allow-production`.

**Several hosts** at once: pick them with `--tag`, a list of names, or
`--all` for every host a query matches.

```bash
haven exec --tag node --fail-fast -- 'nvm install 24 && node -v'
haven exec web1,web2,web3 -- uptime
haven exec --all --parallel 4 staging -- 'git -C ~/site log -1 --oneline'
```

Hosts run one after another unless `--parallel N` (at most 8), and
`--fail-fast` starts no new host after a failure. Each host's output gets a
`==> name (user@host) <==` header, and a table at the end shows every host's
status (`ok`, `failed`, `timeout`, `skipped`, `not run`, `interrupted`).
Production hosts are skipped unless you pass `--allow-production`. Ctrl-c
stops cleanly and lists what didn't run.

`--timeout` and ctrl-c stop haven's ssh, but a command that is already
running on the server may carry on: without a terminal, the server gets no
hangup.

### Linking a project to its servers

`haven link` writes down which servers a project runs on, so you (and your
coding assistant) don't have to search for them:

```bash
cd ~/code/acme-shop
haven link production acme-shop
haven link staging acme-staging --path /var/www/staging
haven servers --here            # just these two, as JSON, from any subdirectory
```

This creates a `.haven` file that you can commit:

```toml
[production]
host = "web@acme-shop.example"
path = "/var/www/site"

[staging]
host = "web@staging.acme-shop.example:2222"
path = "/var/www/staging"
```

Use the names with an `@` from any directory in the project:

```bash
haven @staging                                 # ssh, starting in /var/www/staging
haven exec @staging -- wp plugin list
haven file read @production:wp-config.php      # /var/www/site/wp-config.php
haven cp @production:.env ./.env.production
```

- `@staging:wp-config.php` starts in the project's directory on the server,
  while `acme-staging:wp-config.php` starts in the login directory.
  `@staging:~/x` is still the login directory.
- `@name` works in `haven`, `ssh`, `get`, `exec`, `file` and `cp`. It only ever
  means a link of this project: an unknown name is an error, not a search.
  (PowerShell needs quotes: `'@staging'`.)
- Names are up to you (`production-worker`, `shop-nl`). Add
  `environment = "production"` (or `--env`) when the name doesn't say it.
- The file contains logins and server paths, but never keys, jump hosts or ssh
  options. Think twice before committing it to a public repository.
- haven looks each login up in your own host list (same user, hostname and
  port; the path decides between several) and never connects to one that is
  only in the file. For a missing host it shows the `haven add` command.
- A link counts as production when your host list or the file says so, so
  `haven exec @production`, changing files on it and copying to it need
  `--allow-production`. The file can't turn that off.

### Using haven from an LLM

haven can be driven by an LLM or a script: nothing prompts and everything has
JSON output. `haven llm` prints a guide aimed at LLMs; point your assistant at
it, for instance with "Run `haven llm` to learn how to use haven" in
`CLAUDE.md` or `AGENTS.md`.

```bash
haven servers --here                            # the servers of this project (JSON)
haven servers                                   # which hosts exist (JSON)
haven file list acme:/var/www/site              # list a directory
haven file read acme:wp-config.php --numbered   # --offset/--limit for big files
haven file tail acme:storage/logs/laravel.log --lines 200
haven file grep acme:'/var/log/nginx/access.log*' -i wp-login   # files, directories, globs; .gz too
haven file hash ./composer.lock acme:composer.lock   # sha256sum-style; also file stat
echo 'hello' | haven file create acme:/tmp/hello.txt
haven file modify acme:/tmp/hello.txt --old hello --new goodbye
haven file modify acme:/tmp/hello.txt --append --content '!'
haven file delete acme:/tmp/hello.txt
```

| Verb | What it does |
|------|--------------|
| `list` | a directory, with type, size, permissions and modification time in `--json` |
| `read` | a text file; `--offset`/`--limit` for big files, stops after 1 MiB |
| `tail` | the last `--lines` lines, read backwards from the end, so big logs are quick |
| `grep` | a file, a directory or a glob; `-E`, `-i`, `--context`, `--max` |
| `stat` | type, size, permissions and modification time, without reading the file |
| `hash` | a `sha256sum`-style checksum, to compare a file across hosts |
| `create` | a new file from `--content` or stdin |
| `modify` | replace text (`--old`/`--new`), `--append` or `--overwrite` |
| `delete` | files; directories need `--recursive` |

Locations are local paths or `host:path`, like `haven cp`. A host query must
match exactly one host (no picker). Content comes from `--content` or stdin.
For commands the file verbs can't cover there is `haven exec` (see
[Running commands](#running-commands)).

The commands are cautious by default: `create` won't replace a file without
`--force`, `modify --old` needs the text to occur exactly once (or `--all`),
`delete` won't remove a directory without `--recursive` and never the root or
home directory, and writes are atomic. `grep` streams the files and matches
inside haven, so nothing runs on the server; `read`, `tail` and `grep` unpack
gzip files (rotated logs) by themselves. Changing files on a host whose
environment is `production` is refused unless you pass `--allow-production`;
reading, searching and listing are always allowed.

### Storage

Hosts live in a SQLite database at `$XDG_CONFIG_HOME/haven/haven.db`
(default `~/.config/haven/haven.db`). Override it with `HAVEN_DB` or `--db`.

Use `haven export > hosts.toml` / `haven import hosts.toml` for bulk edits,
backups and syncing between machines. `haven import` also reads a plain-text
list with one `name | user@host` per line (`--format txt`).

### Shell completion

```bash
# zsh
haven completion zsh > "${fpath[1]}/_haven"
# bash
haven completion bash > /etc/bash_completion.d/haven
# fish
haven completion fish > ~/.config/fish/completions/haven.fish
```

---

## Contributing

Bug reports, ideas and pull requests are welcome. See
[CONTRIBUTING.md](CONTRIBUTING.md) for how to build haven, run the tests and
find your way around the code. To report a security problem, see
[SECURITY.md](SECURITY.md).

## License

haven is released under the [MIT License](LICENSE).
