# Contributing to wc-fuse

## Layout

- `policy/`, the permissions engine.
- `fusefs/` — the policy-enforcing passthrough filesystem (go-fuse loopback).
- `daemon/` — the control-socket server, `SO_PEERCRED` authorization, and the per-project mount lifecycle.
- `cmd/wc-fuse-daemon/`, the FUSE (user unit) daemon
- `ansible/`, the role and playbooks that provision the host (units, tmpfiles, policy).
- `ansible/roles/wc_fuse/files/wc-config/`, the policy submodule (tracks `main`).
- `Makefile`, the build and provisioning entry points.
- `scripts/tests/`, test suites

The in-pod client lives in the separate `wc-fuse-client` repo and imports this repo's `protocol` package for the control-socket wire types.

## Docs & Examples

### Timeline example

With `--workspace /dev/wc/workspace`, an allowlist containing `/srv`, and targets mapping to presets `base` and `ro`. Holders and active mounts are shown after each event:

| Step | Call                               | Effect                                                             | Holders            | # active mounts |
| ---- | ---------------------------------- | ------------------------------------------------------------------ | ------------------ | --------------- |
| 1    | `mount s1 /srv/ex-dir base`        | Creates mount at `/dev/wc/workspace/b00abf8ff672f2d4`              | base `{s1}`        | 1               |
| 2    | `mount s2 /srv/ex-dir base`        | Adds holder to `/dev/wc/workspace/b00abf8ff672f2d4`                | base `{s1, s2}`    | 1               |
| 3    | `mount s3 /srv/ex-dir ro`          | Creates a separate mount at `/dev/wc/workspace/097d50f1780cad71`   | ro `{s3}`          | 2               |
| 4    | `mount s4 /srv/ex-dir2 base`       | Creates mount at `/dev/wc/workspace/b6d72a8b5a6f86d0`              | `{s1, s2, s3, s4}` | 3               |
| 5    | `unmount s1 /srv/ex-dir`           | Removes s1's hold on every preset mount for `/srv/ex-dir`          | `{s2, s3, s4}`     | 3               |
| 6    | `unmount s2 /srv/ex-dir`           | Unmounts `/dev/wc/workspace/b00abf8ff672f2d4`: no holders are left | `{s3, s4}`         | 2               |
| 7    | session-less `unmount /srv/ex-dir` | Force teardown of every preset mount for `/srv/ex-dir`             | `{s4}`             | 1               |

After step 7:

- Three distinct mountpoints have been created: `b00abf8ff672f2d4` (`/srv/ex-dir`, `base`), `097d50f1780cad71` (`/srv/ex-dir`, `ro`), and `b6d72a8b5a6f86d0` (`/srv/ex-dir2`, `base`).
- One mount is active: `/srv/ex-dir2` with `base`.
- Two mounting locks remain: one per source directory.
- Three mountpoint directories remain. Unmount does not delete them.
- A later `mount /srv/ex-dir base` reuses `b00abf8ff672f2d4`; `mount /srv/ex-dir ro` reuses `097d50f1780cad71`.

Note: force teardown will leave other holders with a broken filesystem. @TODO leases.

### Mounting lock

A mounting lock is used when performing mounting operations.

The lock is held for the duration of one `Mount` or `Unmount` call and released when that call returns. It is not held while the mount is live, and file I/O does not take it.

Each source directory has its own mounting lock; presets for the same source directory share that lock.

For example,

- Two callers asking for `/srv/ex-dir` (same or different preset) might contend on a mounting lock.
- Two callers asking for `/srv/ex-dir1` and `/srv/ex-dir2` respectively will not contend on a mounting lock.

In the [timeline example](#timeline-example):

| Step | Operation                       | Mounting lock  | Held across                                         | Notes                                      |
| ---- | ------------------------------- | -------------- | --------------------------------------------------- | ------------------------------------------ |
| 1    | `Mount(s1, /srv/ex-dir, base)`  | `/srv/ex-dir`  | Mountpoint creation, `mounter.Mount`, map insertion | Released when `Mount` returns              |
| 2    | `Mount(s2, /srv/ex-dir, base)`  | `/srv/ex-dir`  | Holder insertion                                    | Waits if event 1 still holds the lock      |
| 3    | `Mount(s3, /srv/ex-dir, ro)`    | `/srv/ex-dir`  | Mountpoint creation, `mounter.Mount`, map insertion | Creates a separate preset mount            |
| 4    | `Mount(s4, /srv/ex-dir2, base)` | `/srv/ex-dir2` | Mountpoint creation, `mounter.Mount`, map insertion | Does not wait for `/srv/ex-dir` operations |
| 5    | `Unmount(s1, /srv/ex-dir)`      | `/srv/ex-dir`  | Holder removal                                      | Released when `Unmount` returns            |
| 6    | `Unmount(s2, /srv/ex-dir)`      | `/srv/ex-dir`  | Last-holder check, `server.Unmount`, map removal    | Released when `Unmount` returns            |
| 7    | `Unmount("", /srv/ex-dir)`      | `/srv/ex-dir`  | Force teardown of every preset mount, map removal   | Released when `Unmount` returns            |

## Testing

`scripts/tests/` suites must pass before commit. pre-commit runs them.

```sh
pre-commit run
```

It is highly advised to run tests before making modifications to set a baseline.

The real-mount suite is opt-in via `WC_FUSE_MOUNT_TEST=1`.
