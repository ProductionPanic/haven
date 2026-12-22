# haven for LLMs

haven keeps a list of the user's SSH servers. You can use it to find those
servers and to read and change files on them (or on the local disk) without
a terminal UI. Everything below is non-interactive: no prompts, no pickers.

## 1. Find the server

**Working in a project? Try this first:**

```
haven servers --here
```

It lists only the servers linked to the project you are in, from its `.haven`
file. Each has the fields below plus `link` (what it is for this project,
such as `production` or `staging`) and `path` (the project's directory on that
server; use it instead of `remote_path`). Links without a matching host are
reported on stderr: tell the user, and don't run the suggested `haven add`
yourself unless they ask, because the login comes from a file in the project.
Without a `.haven` file it fails; then search all servers:

```
haven servers [query] [--tag TAG]
```

Prints a JSON array. Fields that matter:

- `name`: the server's name. Use it as `name:` in front of a path.
- `file_prefix`: that prefix, ready to paste (`acme:`).
- `user`, `hostname`, `port`: the login, as separate fields (`target` is
  `user@hostname`). `user` is empty when ssh picks it.
- `production`: true for production hosts. Changing files there is guarded
  (see "Safety").
- `remote_path`: the site or project directory on the server, when set.
- `notes`, `tags`: context the user wrote down.
- `ssh_ok`: result of the last login check; `null` means never checked,
  `false` means logging in failed (see `check_error`).

If you need the login for a tool haven doesn't cover, don't parse JSON in
a pipe; ask haven directly:

```
haven get acme --format '{{.User}}@{{.Hostname}}:{{.Port}}'
```

`haven get acme` alone prints `user@host`. A plain `ssh user@host` can still
differ from haven's own connection when the host has a jump host, a key or
extra ssh options, so prefer haven's commands when they do the job.

`haven link <name> <host>` (say `haven link staging acme-staging`) writes a
server to the project's `.haven` file. Use it when the user asks to link one;
it won't replace an existing link without `--force`.

A query must match exactly one host. If it matches several, haven fails and
lists them; use the exact `name` instead.

## 2. Address files: `host:path` or a local path

- `acme:/var/www/site/index.php`: absolute path on the server `acme`.
- `acme:wp-config.php`: relative paths start in the login directory
  (`~` and `~/x` work too).
- `@staging:wp-config.php`: a server from the project's `.haven` file, by its
  `link` name. Relative paths start in the **project's directory** on that
  server (the `path` in `haven servers --here`), not in the login directory
  as with `acme:`; use `@staging:~/x` for the login directory. `@staging`
  also works in `exec`, `get`, `ssh` and `cp`, and `exec @staging` starts in the
  project's directory. An unknown name is an error, never a search. It
  counts as production when haven or the `.haven` file says so. Prefer
  this over the host's name when you work in a linked project.
- `./notes.txt`, `/tmp/x`, `~/x`: local paths. Anything without a `host:`
  prefix is local.

## 3. Commands

All `haven file` commands take `--json` for structured output. On failure
they print the reason to stderr and exit with status 1.

### List a directory

```
haven file list acme:/var/www/site [--json]
```

With `--json` every entry has `type`, `size`, `mode` (permissions),
`modified` (full timestamp) and `link`, so you don't need `ls -la` over ssh.

### Read a file

```
haven file read acme:/var/www/site/wp-config.php
haven file read acme:/var/log/app.log --offset 200 --limit 50 --numbered
```

Prints the content only (with `--json`: path, size, `start_line`, `end_line`,
`truncated`, `content`). Output stops after 1 MiB; a note on stderr tells you
which `--offset` to continue from. Binary files are refused. For the end of
a big log use `file tail`; to find something in it use `file grep`.

### Look at the end of a big file

```
haven file tail acme:storage/logs/laravel.log
haven file tail acme:/var/log/nginx/error.log --lines 500
```

Prints the last `--lines` lines (default 100). It reads backwards from the
end, so a 40 MB log is as quick as a small one. Use this instead of
`file read` for logs. With `--json`: path, size, `compressed`, `lines`,
`truncated`, `content`.

### Search files

```
haven file grep acme:storage/logs/laravel.log 'production.ERROR' --max 50
haven file grep acme:/var/log/nginx/ -E ' 50[0-9] ' --context 2
haven file grep acme:'/var/log/nginx/access.log*' -i 'wp-login' --json
```

The pattern is plain text; `-E` makes it a regular expression (Go syntax),
`-i` ignores case, `--context N` (`-C`) adds lines around each match. The
location is a file, a directory (searched recursively, binary files
skipped) or a glob in the last part of the path (quote it, so your shell
doesn't expand it). Output is `line:text` for one file and
`path:line:text` otherwise. It stops after `--max` matches (default 1000)
or 1 MiB of output, with a note on stderr. Exit status: 0 with matches,
1 without (nothing printed), 2 on an error. With `--json`: `matches`
(`path`, `line`, `text`, `before`, `after`), `files_searched`, `skipped`,
`truncated`.

Gzip-compressed files (rotated logs like `access.log.2.gz`) are unpacked
automatically by `read`, `tail` and `grep`; no need for `zcat`. None of
these need `--allow-production`: reading is always allowed.

### Compare files without reading them

```
haven file stat acme:bootstrap/cache/config.php ./.env acme:.env --json
haven file hash ./composer.lock acme:composer.lock staging:composer.lock
```

`stat` gives type, size, permissions, the full modification time and a
symlink's target, for any mix of hosts and local paths (`--json`: an array).
Remote times are whole seconds (SFTP has no more), local ones are exact.
`hash` prints `<sha256>  <location>` per file, like `sha256sum` (`--algo md5`,
`sha1` or `sha512`); equal hashes mean equal files. The file is streamed to
haven to hash it, so it costs a download but none of your context.

### Create a file

```
haven file create acme:/tmp/hello.txt --content 'hello'
haven file create acme:/var/www/site/robots.txt <<'EOF'
User-agent: *
Disallow: /private/
EOF
```

Content comes from `--content` or stdin; use stdin (a heredoc) for anything
multi-line or with quotes. It fails if the file exists (`--force` replaces
it) or the parent directory is missing (`--parents` creates it). Empty
content is refused unless you pass `--empty`.

### Modify a file

Pick exactly one mode:

```
# replace text: --old must occur exactly once (or pass --all)
haven file modify acme:wp-config.php --old "'WP_DEBUG', false" --new "'WP_DEBUG', true"

# append (content from --content or stdin)
echo 'Disallow: /tmp/' | haven file modify acme:/var/www/site/robots.txt --append

# replace the whole file
haven file modify ./notes.txt --overwrite --content 'fresh start'
```

The file must exist. Permissions are kept. Binary files and files over
10 MiB are refused. If `--old` is not found or is not unique, nothing is
changed: read the file again and copy the text exactly, with more
surrounding lines if it must be unique.

### Delete

```
haven file delete acme:/tmp/old.log
haven file delete --recursive acme:/tmp/build-cache
```

Directories need `--recursive`. All paths are checked before anything is
deleted. The filesystem root and the home directory are never deleted.
(`haven rm` is something else: it removes a server from haven's list. Don't
use it unless the user asks.)

### Run a command

```
haven exec acme -- git status --short
haven exec acme -- php artisan about --only=environment
haven exec --cwd /tmp acme -- 'ls -la | head'
haven exec --json --timeout 5m acme -- npm ci
haven exec acme -- php < script.php        # stdin is passed on
```

Runs over ssh without a terminal, in a bash login shell that also loads nvm
(so `node`/`npm` work), starting in the host's `remote_path` (or the login
directory; `--cwd` picks another). The words after `--` are joined with
spaces and run by bash, like ssh. haven's own flags go before the host.
haven exits with the command's status: 124 when `--timeout` stopped it,
255 when ssh couldn't connect. With `--json`: `exit_code`, `stdout`,
`stderr` (1 MiB each, then `truncated`), `duration_ms`, `timed_out`.

`--timeout` stops haven's ssh, but a command already running on the
server may carry on (there is no terminal to hang up), so don't count on it
to undo anything.

**Several hosts** at once:

```
haven exec --tag node --fail-fast -- 'nvm install 24 && node -v'
haven exec web1,web2,web3 -- git -C ~/site status --short
haven exec --all staging --parallel 4 --json -- uptime
```

Pick hosts with `--tag` (no host argument), a comma-separated list of
names, or `--all <query>` (without `--all` a query must match one host).
They run one after another unless `--parallel N` (at most 8); prefer one
at a time for changes, with `--fail-fast` so a failure stops the rest.
Production hosts are **skipped** (and listed as such) unless you pass
`--allow-production`. Text output has a `==> name (user@host) <==` header
per host and a table `NAME STATUS EXIT DURATION NOTE` at the end; statuses
are `ok`, `failed`, `timeout`, `skipped`, `not run` and `interrupted`. With
`--json`: an array, one object per host, with the fields above plus
`status` and `reason`. Exit status 1 when any host failed. Before changing
many hosts, run a harmless command (`node -v`) on all of them first, and
show the user the list.

**Prefer the `file` commands** whenever they can do the job: reading,
searching and editing through them is safer (atomic writes, `--old` must be
unique, nothing runs on the server). Use `exec` for what they can't do:
artisan, wp-cli, git, composer/npm, a deploy script, a database dump. Use
`--timeout` for anything that might hang or wait for input.

## 4. Safety

- Writes are atomic: data goes to `name.haven-part` and replaces the file
  only when complete.
- `create`, `modify` and `delete` on a **production** host, and `haven cp` to
  one, fail with a clear message unless you add `--allow-production`. Only
  add that flag when the user explicitly asked for a change on that production
  server; say which server and file you are changing first.
- `exec` can change anything, so it is treated as a write: on a production
  host it fails unless you add `--allow-production`, with the same rule:
  only when the user asked for that command on that server. Before a
  risky change (a migration, an import), offer a backup first, e.g. a
  database dump.
- Never guess a server name or path. List first (`haven servers`,
  `haven file list`), then read, then change.
- Don't run `haven` without arguments or `haven files`: those open
  full-screen UIs that need a human.
- Only run `haven upgrade` when the user asks for it; it installs software.
  `haven upgrade --check --json` is fine to see whether an update exists.

- **Host key failures** ("Host key verification failed"): run
  `haven check <host>`. It shows what the server offers, what
  known_hosts has (file and line) and which name ssh looked up there
  (`host_key` in `--json`).
  - Status `unknown` (a server haven never connected to): add
    `--accept-new` to `check`, `file`, `cp` or `exec`. It only adds keys
    that aren't known yet.
  - Status `changed`: **stop and tell the user**, with both fingerprints.
    A changed key can be a reinstalled server or an attack. Never run
    `haven trust --fingerprint` yourself with the fingerprint from this
    output; the user must check it with whoever runs the server, and run
    it or tell you the fingerprint they checked.

## 5. Typical workflows

**Edit a setting on a server**

1. `haven servers acme` to confirm the name and whether it is production.
2. `haven file read acme:/var/www/site/.env --numbered` to see the file.
3. `haven file modify acme:/var/www/site/.env --old 'APP_DEBUG=true' --new 'APP_DEBUG=false'`
4. `haven file read acme:/var/www/site/.env` to verify.

**Copy whole files or directories between machines** with `haven cp`:

```
haven cp --overwrite ./dump.sql acme:/tmp/
haven cp acme:/var/www/site/wp-config.php ./backup/
```

Without `--overwrite`, `--skip`, `--newer` or `--rename`, `cp` skips files that
already exist and fails when it has no terminal to ask. Copying **to** a
production host fails unless you add `--allow-production`; copying from one is
always allowed.

**Check that servers are reachable**

```
haven check --json          # exit status 1 when a login fails
```
