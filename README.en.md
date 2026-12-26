# ssh-mcp

A session-based SSH MCP Server. Implemented in Go and compiled into a single static binary — copy it via `scp` straight onto a LAN board to run.

- 17 tools: session lifecycle `ssh_start` / `ssh_exec` / `ssh_close` / `ssh_list` / `ssh_hosts` / `ssh_install`; remote development `ssh_kill` / `ssh_ls` / `ssh_cat` / `ssh_write` / `ssh_grep` / `ssh_glob` / `ssh_mkdir` / `ssh_delete` / `ssh_move` / `ssh_sync` / `ssh_push`
- Supports `~/.ssh/config` host aliases: pass an alias such as `dev` directly to `host`
- Multi-session state is fully isolated, with reuse, idle reclamation, reconnect, and timeout control
- Transports: stdio (default, launched by the MCP client) / Streamable HTTP (long-running process, token auth)

**Full documentation**: [`code/README.md`](code/README.md) — installation, configuration, CLI, tool table, troubleshooting
**Technical specification**: [`docs/spec.md`](docs/spec.md) — interface definitions, core logic, error codes, acceptance checklist

## Directory Layout

```
├── docs/spec.md      # Technical specification (single source of truth)
├── code/              # Go implementation
│   ├── cmd/ssh-mcp/   # Production entry point (cobra command tree)
│   ├── cmd/devcheck/  # On-device acceptance tool (business layer + protocol layer)
│   ├── internal/      # cli / config / contracts / logx / mcp / mcperrors / session / sshconfig / sshx / tools / version
│   └── tests/         # Unit + integration + real stdio subprocess + stdout purity tests
└── LICENSE
```

## Quick Start

The only build entry points are the two scripts in the repository root; all output goes to `dist/` in the root:

```bash
./build.sh           # all: vet + test + current-platform binary + all-platform packages
./build.sh dev       # build current-platform binary only
./build.sh deploy    # cross-compile all platforms + packages + .sha256 + auto-install current-platform package
./build.sh clean     # remove dist/

build.cmd dev        # Windows entry point; commands match build.sh
```

`deploy` automatically installs the current-platform package at the end: on Windows to `D:\workbench\apps\ssh-mcp`,
on Linux to `/opt/ssh-mcp`. Installation `cd`s into the install root before unpacking and only overwrites
`bin/`, `etc/`, `man/`, `lib/`, `includes/`; user data under `var/` is preserved. Override the destination with
`INSTALL_ROOT=<path>`, or disable auto-install with `INSTALL=0`.

Package naming: `<product>-<version><stage>-<OS>-<arch>[-<locale>].<extension>`.

- Stage: `STAGE=alpha|beta|rc|final` (default `final`, no suffix for a final release), `STAGE_NUM=1..n`
- Locale: no tag by default, meaning the default Chinese build; for non-Chinese builds set `LOCALE=en_US` or another Unicode CLDR underscore form; `zh_Hans_CN` distinguishes Simplified/Traditional
- Example: `ssh-mcp-1.0.0-linux-amd64.tar.gz` (final release, default Chinese), `ssh-mcp-1.0.0-rc2-linux-amd64-en_US.tar.gz` (release candidate)

`-` separates top-level fields, while `_` separates language/script/REGION only inside the locale field, for easy dynamic parsing. Package directories are
`bin/`, `etc/ssh_mcp/`, `man/`, `lib/`, `includes/`, `var/logs/`,
the executable is always `bin/ssh-mcp` (`bin/ssh-mcp.exe` on Windows),
and each archive is accompanied by a matching `.sha256` file.

## Command Line

```bash
ssh-mcp version                              # print version
ssh-mcp token                                # generate an MCP access token
ssh-mcp serve                                # stdio transport (default)
ssh-mcp serve --http --addr 0.0.0.0:8080    # HTTP long-running process, token auth
ssh-mcp serve --http --daemon --pid-file /var/run/ssh-mcp.pid
ssh-mcp stop --pid-file /var/run/ssh-mcp.pid --wait 10s
```

When invoked without a subcommand, it defaults to `ssh-mcp serve`, compatible with configuring it directly as an MCP client subprocess.
