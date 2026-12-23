# gamal

gamal deploys containerized apps to Docker hosts without downtime. One static
binary holds the deploy tool and gamal-proxy, the reverse proxy it puts in
front of the apps. It is built for a few hosts that build their own images:
when every target is the local machine, gamal builds into the local Docker
engine and runs everything without SSH or a registry round trip.

## Install

Building requires Go 1.27+. Deploying requires Docker locally and on each target
host, plus SSH access for remote targets.

```sh
git clone https://github.com/beint-no/gamal.git
cd gamal
make test
make install        # installs ~/.local/bin/gamal
```

To start a new project, run `gamal init`. It writes `config/deploy.yml` and
`.gamal/secrets`.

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
  driver: docker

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

Other top-level keys: `retain_containers`, `deploy_timeout`, `drain_timeout`,
`readiness_delay`, `stop_timeout`, `primary_role`, `labels`, `logging`,
`hooks_path`, `secrets_path`, `run_directory`, and `network` (the Docker
network shared by the proxy and the apps, `gamal` by default). A destination
overlay `config/deploy.<destination>.yml` is merged over the base file with
`-d <destination>`, which also reads `.gamal/secrets.<destination>`.

A key gamal does not know is an error, and so is a value of the wrong kind, so
a misspelt setting cannot be silently ignored. Durations are seconds (`90`,
`0.5`) or `1m30s`; switches are `true` or `false`. Numbers and dates in `env`
reach the container as written. A role's `proxy` section overrides single
settings of the top-level one. Only `service` and `servers` are required: `image` defaults to the
service name, and a `registry` (`server`, `username`, `password`) is needed
only to deploy to hosts other than the one gamal runs on.

`gamal config` prints the resolved configuration. Containers receive
`GAMAL_VERSION`, `GAMAL_CONTAINER_NAME`, `GAMAL_HOST` and, with a destination,
`GAMAL_DESTINATION`. Hooks in `.gamal/hooks` run around deploys with
`GAMAL_*` variables unless `--skip-hooks` is given.

## Deploy

Run gamal from the application root:

```sh
gamal doctor                                      # check config and hosts
gamal plan --version="$version"                    # preview commands
gamal deploy --skip-hooks --version="$version"     # deploy
gamal deploy -d staging --version="$version"       # deploy a destination
```

`--version` selects the application image version; `gamal version` prints the
CLI version. Use `--hosts`, `--roles`, or `--primary` to limit a command, and
`--config-file` to use a non-default config path.

For a same-host deployment, use the Docker builder driver. gamal builds into
the local Docker engine and runs the image from there; nothing is pushed or
pulled.

## Commands

| Command | Purpose |
| --- | --- |
| `deploy`, `redeploy`, `rollback`, `setup`, `remove` | Manage a rollout |
| `doctor`, `plan`, `config`, `details`, `audit` | Inspect before or after a rollout |
| `app …` | Manage application containers, logs, and commands |
| `proxy …` | Manage `gamal-proxy` |
| `build …`, `registry …` | Manage images and registry access |
| `lock …`, `prune …`, `server …` | Manage deployment infrastructure |

Run `gamal help` or `gamal <command> --help` for flags and subcommands.

## Layout on a host

gamal keeps its files in `.gamal` under the deploying user's home directory:

- App environment: `.gamal/apps/<service>/env/roles/<role>.env`
- Deploy lock: `.gamal/lock-<service>[-<destination>]`
- Audit log: `.gamal/<service>-audit.log`
- Proxy files: see below

Containers are named `<service>-<role>-<version>`, labelled `service`, `role`
and `destination`, and attached to the `gamal` Docker network.

## gamal-proxy

gamal-proxy routes each host name to the one running container of its
service, with Let's Encrypt certificates. A deploy starts the new container,
waits for its health check, switches traffic, and lets the old container
finish its requests. A request whose target cannot be reached, because its
container is restarting or was replaced outside a deploy, is tried again for
up to five seconds before it fails, as long as it has no body or its body was
buffered in memory. An interrupted deploy stops the container it started,
unless traffic already goes to it. Each service has one target; there are no path
prefixes, rollouts, custom certificates, HTTP/3 or metrics.

The proxy is the gamal binary itself, run as `gamal proxyd` in the
`gamal-proxy` container. The first deploy builds the image
`gamal-proxy:<revision>` on the host from the running binary, so there is
nothing to pull. The revision identifies the proxy's own code, so it changes
only in gamal releases that change the proxy. gamal must run on Linux to build
the image.

The container runs as the deploying user and keeps everything in plain files
of that user:

| Path on the host | Contents |
| --- | --- |
| `.gamal/proxy/options` | Extra `docker run` options, such as the ports to publish (default `--publish 80:80 --publish 443:443 --log-opt max-size=10m`) |
| `.gamal/proxy/data/state.json` | Services and targets, restored when the proxy starts |
| `.gamal/proxy/data/certs/<host>` | Certificate and key of each host |
| `gamal-proxy-logs/YYYY-MM-DD.jsonl` | One JSON line per request and proxy event, one file per UTC day, kept 14 days |

`docker logs gamal-proxy` holds the proxy's own events (starts, deploys,
errors) but not requests.

After upgrading to a gamal with a changed proxy, a deploy says that the running
proxy is older. Replace it with:

```sh
gamal proxy image     # optional: build ahead, so the reboot only swaps containers
gamal proxy reboot
```

The reboot builds the image before it stops anything. Connections are refused
for about a second while the containers swap; state, certificates and logs
carry over because they live on the host.

## History

gamal started as a Go port of Kamal. [history.md](history.md) tells how it
became its own project.
