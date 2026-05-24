# quadlet-up

> [!WARNING]
> This is a completely vibe-coded MVP. It is **not actively maintained** and
> **not meant to be used** for anything beyond experimentation. No guarantees
> about correctness, no roadmap, no support. If it breaks your stack, you
> get to keep both pieces.

`docker compose up` for [Podman Quadlets](https://docs.podman.io/en/latest/markdown/podman-systemd.unit.5.html).

Reconciles the running set of systemd units with the set of `.container` /
`.volume` / `.network` / `.pod` / `.image` / `.build` / `.kube` source files
on disk: starts what's missing, restarts what's changed, stops what's been
removed, and shows live progress while it does it.

Born out of [containers/podman#28635](https://github.com/containers/podman/discussions/28635).

## What it does

Running `quadlet-up up`:

1. Discovers every quadlet source file in the standard search paths
2. SHA-256 hashes each source (and, for `.build` units, every file in the
   build context, honoring `.containerignore`)
3. Compares against the last applied state stored on disk
4. Runs `systemctl daemon-reload` so the Quadlet generator regenerates units
5. Queries `systemctl show` for the live state of every tracked unit so it
   can also catch drift from changes made outside of `quadlet-up` (a unit
   that's `failed`, was stopped manually, or whose generator silently
   dropped the source). Drift detection only applies to long-running kinds
   (`.container`, `.pod`, `.kube`) — oneshot kinds (`.build`, `.image`,
   `.volume`, `.network`) go inactive after success by design and are
   exempt
6. In parallel, up to a configurable cap:
   - **stops** units whose source file was removed
   - **restarts** units whose source (or build context) changed, or whose
     live state shows `failed`
   - **starts** units that are new, or whose live state is `inactive` /
     `not-loaded` despite the source being unchanged
   - **cascades** restarts to `.container`s that consume a changed `.build`
     (matched by `Image=foo.build` or `Image=` against the build's
     `ImageTag=`)
7. Tails `journalctl -fu <unit>` while each unit is starting and surfaces the
   latest line under it — so you watch layer pulls, build steps, and notify
   status text in real time
8. On failure, fetches the recent journal entries for the failed unit and
   prints them inline (so you don't have to ssh in to find out why)
9. Persists the new state — *only* for units that actually succeeded. Failed
   units stay marked as needing work so they're retried on the next run.

## Install

Requires a Linux host with podman + systemd at runtime.

Pre-built `linux/amd64` binaries are attached to each [GitHub
release](https://github.com/MatthiasGrandl/quadlet-up/releases) as
`quadlet-up-linux-amd64.tar.gz`:

```bash
curl -L https://github.com/MatthiasGrandl/quadlet-up/releases/latest/download/quadlet-up-linux-amd64.tar.gz \
  | sudo tar -xz -C /usr/local/bin/
```

Or build from source (Go 1.26+):

```bash
git clone https://github.com/MatthiasGrandl/quadlet-up
cd quadlet-up
go build -o quadlet-up .
```

## Usage

```
quadlet-up [global flags] <command> [command flags]

Commands:
  up      Reconcile system state with quadlet sources (default)
  diff    Show what 'up' would do, without changing anything
  down    Stop every unit currently tracked in state and clear it

Global flags:
  --user           Operate on per-user systemd (default)
  --system         Operate on system-wide systemd (requires root)

'up' flags:
  --no-prune       Do not stop units whose source files have been removed
  --dry-run        Equivalent to running 'diff'
  --parallel N     Max concurrent systemctl invocations (default 4)
  --rebuild        Force-restart every .build unit (like compose --build)
  --strict         Exit non-zero when any single unit fails (default off)
```

### Examples

```bash
# preview what would happen
quadlet-up diff --system

# apply
sudo quadlet-up up --system

# user-mode
quadlet-up up --user

# more parallelism on a beefy host
sudo quadlet-up up --system --parallel 16

# CI: fail the run if any unit failed
sudo quadlet-up up --system --strict

# wipe everything quadlet-up has been managing
sudo quadlet-up down --system

# force-rebuild all .build units (like docker compose up --build)
sudo quadlet-up up --system --rebuild
```

### Build dependencies

`.build` quadlets are watched along with their build context (resolved from
`SetWorkingDirectory=`, defaulting to the directory of the `.build` file).
A change to any non-ignored file in the context bumps the build's hash and
triggers a `restart` of the corresponding `*-build.service`. Podman's layer
cache makes that cheap when nothing actually changed.

`.container` units that reference a `.build` (either via `Image=foo.build`
or via a literal `Image=` matching one of the build's `ImageTag=` values)
are cascade-restarted when their build is rebuilt — so a code change in the
build context propagates all the way to the running container.

`.containerignore` / `.dockerignore` is honored at the build context root.
Globstars (`**`) aren't supported; common patterns like `node_modules`,
`*.log`, `dist/` work.

## State

`quadlet-up` keeps a small JSON file recording the hash of every applied
source:

- system mode: `/var/lib/quadlet-up/state.json`
- user mode: `$XDG_STATE_HOME/quadlet-up/state.json`
  (default: `~/.local/state/quadlet-up/state.json`)

Delete the file to make every quadlet look new on the next run.

## Deploying to a server

`deploy.sh` cross-compiles for `linux/amd64`, rsyncs the binary to a host,
and runs it:

```bash
./deploy.sh user@host -- up --system
./deploy.sh user@host -- diff --system
GOARCH=arm64 ./deploy.sh pi@homelab -- up --system
QUADLET_UP_HOST=user@host ./deploy.sh -- up --system --parallel 8
```

Override env vars: `GOOS`, `GOARCH`, `REMOTE_DIR` (default
`/var/quadlet-up`).

## Limitations / non-goals

- No `**` globstar support in `.containerignore`
- `.image` quadlets do not cascade to dependent containers (only `.build` does)
- The `pod` keyword in a `.build`'s `SetWorkingDirectory=` is treated as
  `unit` (the `.build`'s own dir) — cross-unit pod resolution would need a
  full Quadlet generator pass
- `Service=` overrides in `.kube` units aren't honored — uses the default
  unit-name mapping
- Cascade is single-hop; container-to-container chains via shared volumes
  aren't tracked

## License

MIT
