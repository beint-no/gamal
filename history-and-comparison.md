# History and comparison

gamal began in 2026 as a partial Go port of the modern deployment path in
[Kamal 2.12](https://github.com/basecamp/kamal). It keeps Kamal's configuration
and on-server protocol while optimizing for small deployments that often build
and run on the same host.

It is a separate implementation, not a line-for-line port. License and upstream
attribution are in [LICENSE](LICENSE).

## Design differences

| | gamal | Kamal 2.12 |
| --- | --- | --- |
| Distribution | Single static Go binary (~4.1 MB) | Ruby runtime and gems |
| Local deploys | Runs Docker and file I/O directly without SSH | Uses SSHKit, including for local targets |
| Same-host builds | Builds into the local Docker engine and skips registry push/pull | Pushes to and pulls from a registry |
| Registry login | Password through standard input | Password on the command line |
| Diagnostics | Built-in `gamal doctor` and `gamal plan` | Manual inspection |

The implementation also uses OpenSSH connection sharing (`ControlMaster`),
parallel host execution, direct local environment/audit file I/O, and minimal
Docker CLI round-trips during health checks, stale detection, proxy checks, and
container boot.

## Scope

gamal implements the core deployment path: one or a few Docker hosts, an image
registry, and `kamal-proxy`. It intentionally does not implement accessories,
secret-manager adapters, cloud/hybrid/remote/pack builders, asset bridging,
error pages, custom TLS from secrets, aliases, ERB in YAML, OTEL, or Kamal 1.x
Traefik migration.
