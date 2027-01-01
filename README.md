# gamal

Zero-downtime Docker app deploys and `gamal-proxy` in one static binary. When every target is local, gamal builds straight into the local Docker engine with no SSH or registry round trip.

## Install

Requires Go 1.28+ to build, Docker locally and on each target host, and SSH for remote targets.

```sh
git clone https://github.com/beint-no/gamal.git
cd gamal
make test
make install        # installs ~/.local/bin/gamal
```

Run `gamal init` in a project to scaffold `config/deploy.yml` and `.gamal/secrets`.

## Configuration

`config/deploy.yml` describes one application:

```yaml
service: shop                 # names containers, env files and the deploy lock
image: shop

servers:
  web:
    hosts:
      - 127.0.0.1
    options:                  # extra `docker run` options for this role
      add-host:
        - api.example.com:172.18.0.1

proxy:
  hosts:
    - shop.example.com
  ssl: true                   # Let's Encrypt certificate per host
  app_port: 8080
  healthcheck:
    path: /up
  response_timeout: 30s
  buffering:
    requests: true
    responses: true

builder:
  arch: amd64
  context: "."
  driver: docker              # local Docker engine; no push/pull on same-host deploys

env:
  clear:
    PORT: "8080"
  secret:                     # values come from .gamal/secrets
    - DATABASE_PASSWORD

volumes:
  - /srv/shop/files:/files

ssh:
  user: deploy
```

Other top-level keys: `retain_containers`, `deploy_timeout`, `drain_timeout`, `lock_timeout` (default `10m`, or `deploy_timeout + drain_timeout + 5m` when larger; applies only to automatic deploy locks), `readiness_delay`, `stop_timeout`, `primary_role`, `labels`, `logging`, `hooks_path`, `secrets_path`, `run_directory`, and `network` (shared proxy/app Docker network, default `gamal`). `-d <destination>` merges `config/deploy.<destination>.yml` and reads `.gamal/secrets.<destination>`.

Unknown keys and wrong value types are errors. Durations accept seconds (`90`, `0.5`) or `1m30s`; booleans are `true`/`false`; `env` numbers and dates pass as written. A role's `proxy` block overrides individual top-level proxy keys. Only `service` and `servers` are required (`image` defaults to `service`; `registry` with `server`/`username`/`password` is only needed for remote hosts).

`gamal config` prints the resolved config. Containers receive `GAMAL_VERSION`, `GAMAL_CONTAINER_NAME`, `GAMAL_HOST`, and (with `-d`) `GAMAL_DESTINATION`. Hooks in `.gamal/hooks` run with `GAMAL_*` vars unless `--skip-hooks` is set.

## Deploy

Run from the application root:

```sh
gamal doctor                                   # check config and hosts
gamal plan --version="$version"                # preview commands
gamal deploy --skip-hooks --version="$version" # deploy
gamal deploy -d staging --version="$version"   # deploy a destination
```

`--version` picks the image version (`gamal version` prints the CLI version). Scope runs with `--hosts`, `--roles`, `--primary`, or `--config-file`.

## Commands

| Command | Purpose |
| --- | --- |
| `deploy`, `redeploy`, `rollback`, `setup`, `remove` | Manage rollouts |
| `doctor`, `plan`, `config`, `details`, `audit` | Inspect config and state |
| `app …` | Manage app containers, logs, and exec |
| `proxy …` | Manage `gamal-proxy` |
| `build …`, `registry …` | Manage images and registries |
| `lock …`, `prune …`, `server …` | Manage locks, pruning, and hosts |

Run `gamal help` or `gamal <command> --help` for flags and subcommands.

## Host layout

Files live under the deploying user's `~/.gamal`:

- `.gamal/apps/<service>[-<destination>]/env/roles/<role>.env` — app environment
- `.gamal/lock-<service>[-<destination>]` — deploy lock
- `.gamal/<service>[-<destination>]-audit.log` — audit log

Containers are named `<service>-<role>[-<destination>]-<version>`, labelled `service`, `role`, and `destination`, and attached to the `gamal` network.

## gamal-proxy

Routes each hostname to its service's single running container with Let's Encrypt TLS. Deploys start the new container, wait for a 2xx health check, switch traffic, and drain the old one. Unreachable targets (restarting or externally replaced) retry for up to 5s if the request has no body or its body is buffered in memory. Interrupted deploys stop the new container unless traffic already switched. No path prefixes, canary rollouts, custom certs, HTTP/3, or metrics.

The proxy is the same Linux binary run as `gamal proxyd` inside `gamal-proxy`. The first deploy builds `gamal-proxy:<revision>` locally (the revision changes only when proxy code changes). It runs as the deploying user with host-persisted files:

| Host path | Contents |
| --- | --- |
| `.gamal/proxy/options` | Extra `docker run` flags (default `--publish 80:80 --publish 443:443 --log-opt max-size=10m`) |
| `.gamal/proxy/data/state.json` | Persisted services and targets |
| `.gamal/proxy/data/certs/<host>` | Per-host certificate and key |
| `gamal-proxy-logs/YYYY-MM-DD.jsonl` | Daily UTC JSONL request and proxy logs (14-day retention) |

`docker logs gamal-proxy` holds proxy lifecycle events and errors, not requests.

When a deploy warns that `gamal-proxy` is older than `gamal`, upgrade it with:

```sh
gamal proxy image     # optional: prebuild so reboot only swaps containers
gamal proxy reboot    # builds before stopping; ~1s refused connections; preserves state/certs/logs
```

## History and license

[Project history](history.md) · [ReAI Open Source License](LICENSE)
