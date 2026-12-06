# gamal

gamal deploys containerized apps to Docker hosts without downtime. It began as
a partial Go port of [Kamal 2.12](https://github.com/basecamp/kamal) and keeps
its `config/deploy.yml` format, focused on fast deploys and same-host builds.
One binary holds both the deploy tool and gamal-proxy, the reverse proxy it
puts in front of the apps.

See [History and comparison](history-and-comparison.md) for its origins, design
differences, and intentionally unsupported Kamal features.

## Install

Building requires Go 1.27+. Deploying requires Docker locally and on each target
host, plus SSH access for remote targets.

```sh
git clone https://github.com/beint-no/gamal.git
cd gamal
make test
make install        # installs ~/.local/bin/gamal
```

To start a new project, run `gamal init`. Existing Kamal 2.12 projects can keep
their `config/deploy.yml`, destination overlays, `.kamal/secrets`, and hooks.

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
the local Docker engine and skips the registry push/pull round trip when every
target is local.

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

gamal keeps Kamal's names for what an application sees:

- Docker network: `kamal`
- App environment: `.kamal/apps/<service>/env/roles/<role>.env`
- Deploy lock: `.kamal/lock-<service>[-<destination>]`
- Container labels and names used by Kamal 2.12

## gamal-proxy

gamal-proxy routes each host name to the one running container of its
service, with Let's Encrypt certificates. A deploy starts the new container,
waits for its health check, switches traffic, and lets the old container
finish its requests. [History and comparison](history-and-comparison.md#gamal-proxy)
covers how it relates to kamal-proxy.

The proxy is the gamal binary itself, run as `gamal proxyd` in the
`gamal-proxy` container. The first deploy builds the image `gamal-proxy:<version>`
on the host from the running binary, so there is nothing to pull and the proxy
always matches the gamal that deploys. gamal must run on Linux to build it.

The container runs as the deploying user and keeps everything in plain files
of that user:

| Path on the host | Contents |
| --- | --- |
| `.kamal/proxy/options` | Extra `docker run` options, such as the ports to publish (default `--publish 80:80 --publish 443:443 --log-opt max-size=10m`) |
| `.kamal/proxy/data/state.json` | Services and targets, restored when the proxy starts |
| `.kamal/proxy/data/certs/<host>` | Certificate and key of each host |
| `gamal-proxy-logs/YYYY-MM-DD.jsonl` | One JSON line per request and proxy event, one file per UTC day, kept 14 days |

`docker logs gamal-proxy` holds the proxy's own events (starts, deploys,
errors) but not requests.

After upgrading gamal, a deploy says when the running proxy is from another
release. Replace it with:

```sh
gamal proxy image     # optional: build ahead, so the reboot only swaps containers
gamal proxy reboot
```

The reboot builds the image before it stops anything. Connections are refused
for about a second while the containers swap; state, certificates and logs
carry over because they live on the host.
