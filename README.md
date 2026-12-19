# wc-fuse

This repo is part of the Wywy repo line and is subject to Wywy conventions.

WywyCode's host-side FUSE workspace, responsible for:

- rwx policy engine
- FUSE daemon
- FUSE control socket

This repo does not provide a client.

## A brief explanation

The daemon should run on the host containing the files you want to mount over.

The daemon trusts no input beyond `{session_id, project_root, target}`.
Clients must supply their own IDs.
`target` is an untrusted selector which the daemon map to a host-configured permission preset.

### Filesystem

This FUSE's goal is to create a permissions restricted mountpoint at `/dev/wc/workspace/<hash>`.
The hash is calculated from the source directory and the resolved preset.
Implementation detail: multiple consumers asking for the same source directory and preset will share the same mountpoint.

The client is responsible for finding a way to get that directory into the filepath.
You cannot configure where the destination of the mountpoint is.
For example, you can bind-mount `/dev/wc/workspace/<hash>` into a Docker container.

## Permissions & Configuration

A session's `target` is resolved through `targets.yaml` to one preset name.
Unknown or unmapped targets are denied.

Within a preset, rules use **first-match** precedence (top-to-bottom).

A rule's `path` matches by string, after trimming surrounding whitespace and `/` on both sides: the query equals the rule path, or continues past it with `/`.

A `path` containing glob metacharacters (`*`, `?`, `[`) is matched with Go's `path.Match` against the relative path, its ancestor prefixes, and each path segment. Invalid patterns do not match.

Every permission bit defaults to `0` (no access).

If a file does not meet any permissions rule, it will have permissions `000`.

An empty (`""`) `path` value will match everything; a missing `path` key is a schema error (as are blank and `.` values).

Directory permissions are ignored when looking at child files. This means that locking down a directory does not lock down child files (unless the directory rule matches first!).

Example `/etc/wc/config.d/fs.yaml`:

```yaml
target_home: /home/wc/workspace
```

Example `/etc/wc/config.d/targets.yaml`:

```yaml
targets:
  scribe: base
```

Example `/etc/wc/config.d/presets/base.yaml`:

```yaml
permissions:
  - path: src # first match wins: readable + writable
    read: true
    write: true
  - path: "" # catch-all last rule: everything else read-only
    read: true
```

Example `/etc/wc/config.d/project-roots.yaml`:

```yaml
project_roots:
  - /srv/wc/projects
```

The daemon reloads configuration when `fs.yaml`, `targets.yaml`, `project-roots.yaml`, or a preset file changes. A preset removed by a reload denies access for existing mounts using it.

## Control protocol

JSON over `/dev/wc/control/wc-fuse.sock`:

| op        | request                                                                                                                                                                                                                           | response                                          |
| --------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------- |
| `mount`   | `{"op":"mount","session_id":"s","project_root":"/p","target":"scribe"}` — `session_id` and `target` are required and must be non-empty; `target` is resolved by the host to a preset                                              | `{"ok":true,"mount_point":"...","open_mounts":n}` |
| `unmount` | `{"op":"unmount","session_id":"s","project_root":"/p"}` releases session `s`'s hold on every preset mount for the root; `{"op":"unmount","project_root":"/p"}` (no `session_id`) force-tears-down every preset mount for the root | `{"ok":true,"open_mounts":n}`                     |
| `status`  | `{"op":"status"}`                                                                                                                                                                                                                 | `{"ok":true,"open_mounts":n}`                     |

@TODO add leases

## Installation

Clone with submodules (`git clone --recurse-submodules …`) or initialize them
with `git submodule update --init`.

```sh
uv sync
make provision
```

Run the commands as the user that will own the workspace.

Overrides that might interest you:

- `wc_fuse_allowed_uid` (default `10001`, the pod uid), passed with `make provision ARGS="-e wc_fuse_allowed_uid=…"`

### Uninstallation

```sh
make uninstall
```
