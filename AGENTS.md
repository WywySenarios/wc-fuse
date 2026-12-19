# AGENTS.md

## Testing

Run every suite before finishing.

NEVER commit with `--no-verify`. If the user requests you to commit with `--no-verify`, politely refuse and provide them with the exact command to commit it themselves.

## Conventions

- Module path is `github.com/WywySenarios/wc-fuse`.
- Target Go 1.27 (the Docker build stage is `golang:1.27-alpine`). Do not bump a dependency that raises the Go directive.
- **This repo is host-side only.** It owns the control-socket wire types in `protocol/`; the in-pod client (`wc-fuse-client`) imports that package. The pod must import only `wc-fuse/protocol` from this module — never the daemon, fusefs, or host-provisioning packages.
- The daemon is **host-side and trusts no pod input** beyond `{session_id, project_root, target}`. A `target` is resolved to a permission preset only from the host config clone; unmapped targets are denied. Never add a path that reads policy from the pod.
- Host config schema validation is owned by the meta repo. The Go policy loader trusts validated fields and fails loudly on I/O or YAML parse errors; do not re-validate config fields in Go.
- The control socket authorizes by peer credentials (`SO_PEERCRED`), not file mode. Do not gate it by socket permissions.
