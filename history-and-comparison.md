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
| Distribution | Single static Go binary (~10 MB, proxy included) | Ruby runtime and gems |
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
registry, and its own proxy. It intentionally does not implement accessories,
secret-manager adapters, cloud/hybrid/remote/pack builders, asset bridging,
error pages, custom TLS from secrets, aliases, ERB in YAML, OTEL, or Kamal 1.x
Traefik migration.

## gamal-proxy

gamal first drove [kamal-proxy](https://github.com/basecamp/kamal-proxy), which
serves many kinds of deployment. gamal-proxy serves the one gamal makes and
replaced it in gamal 0.2. Since 0.3 it is part of the gamal binary and no
longer shares kamal-proxy's command, state file, or container name.

It leaves out HTTP/3, Prometheus metrics, rollouts, several targets or read
targets per service, path prefixes, wildcard hosts, on-demand TLS, custom
certificates, custom error pages, canonical hosts, cookie path scoping, a
client IP header, TLS policies, pausing, and the `X-Kamal-Target` and
`X-Request-Start` headers.

It differs from kamal-proxy where that served us better:

- Requests are logged to daily files on the host, so replacing the proxy
  container no longer deletes the access log.
- State and certificates are files of the deploying user, not a Docker volume.
- The proxy image is built on the host from the gamal binary; there is no
  image to pull and no proxy version to keep in step.
- Host names match without regard to case.
- The state file is replaced atomically.
- Certificates already issued get their renewal scheduled at startup, not at
  the first request for the host.
- Idle connections to a target close after 30 seconds.
- Requests reach the target without an added `Accept-Encoding: gzip`.
- A response cut off by the target is logged as 502, and a client that leaves
  while its request is buffered as 499.

| | gamal-proxy | kamal-proxy 0.10.3 |
| --- | --- | --- |
| Code without tests | 2,300 lines | 5,600 lines |
| Modules compiled in besides the standard library | 3 | 18 |
| Docker image | 10 MB, holding the 10 MB gamal binary | 103 MB |
| HTTP/2 over TLS, 6 KB pages, 2 cores | 21,000 requests/s, p99 11 ms | 14,000 requests/s, p99 19 ms |
| CPU per request at 500 requests/s | 0.35 ms | 0.43 ms |
| HTTP/2 uploads of 200 KB, 2 cores | 5,700 requests/s | 4,000 requests/s |
| HTTP/2 downloads of 1 MB, 2 cores | 1,070 requests/s | 1,050 requests/s |
| Memory with 500 connections | 51 MB | 55 MB |

Both proxies were measured on the same host with gamal-proxy 0.2.0, each
limited to two cores, in front of the same application. Both lost no request
across 150 deploys made under full load.
