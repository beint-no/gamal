# History

gamal began in 2026 as a partial Go port of
[Kamal 2.12](https://github.com/basecamp/kamal), written to deploy from the
same `config/deploy.yml` with one static binary, without SSH for local targets
and without a registry round trip for same-host builds. Version 0.1 drove
Kamal's proxy, [kamal-proxy](https://github.com/basecamp/kamal-proxy), and
kept Kamal's names on the host.

- **0.2** added gamal-proxy, a smaller replacement for kamal-proxy that kept
  its command line, state file and log format so that it could take over a
  running host in place.
- **0.3** moved the proxy into the gamal binary, which builds the proxy image
  on the host, and put the proxy's logs, state and certificates in plain files
  on the host. Compatibility with kamal-proxy ended here.
- **0.4** renamed what was left: `.kamal` became `.gamal`, the `KAMAL_*`
  variables became `GAMAL_*`, the Docker network is `gamal` by default, and
  the Kamal protocol version check is gone.
- **0.5** rejects unknown configuration keys, makes the registry optional for
  same-host deploys and drops the options that only existed for Kamal
  compatibility.
- **0.5.1** rebuilds gamal and gamal-proxy on Go 1.27.5 with updated
  `golang.org/x` dependencies.
- **0.5.2** stops counting aborted responses as requests in flight and requires
  health checks to return a complete 2xx response before switching traffic.
  The CLI reports the same release for Go and Make builds.
- **0.5.3** cuts proxy hot-path allocations, fixes dial-retry vs draining
  ordering, failed hijack/SSE buffering edge cases, listener/file leaks, and
  concurrent engine output races.
- **0.5.4** stops the new container of an interrupted deploy, so that the next
  deploy does not take the serving one for stale. Configuration values of the
  wrong kind are errors, a role's `proxy` section can override every setting,
  and `env` numbers and dates are passed as written. The proxy keeps logging
  after a failed write, closes WebSockets that arrive during a drain and syncs
  its state file to disk.
- **0.5.5** upgrades gamal and gamal-proxy to Go 1.28rc1 (faster `net/http.Transport`
  connection pooling, idle HTTP/2 serve goroutine exit, and faster builds).
- **0.5.6** simplifies proxy error matching with `errors.AsType`.
- **0.5.7** cuts query strings over 1,024 characters in the access log.
- **0.5.8** stops `deadlineBody` from updating HTTP/2 read deadlines after `ServeHTTP` returns, publishes restored proxy routes before starting certificate renewal, clears backend headers on buffered response errors, and removes dead internal code.
- **0.5.9** survives closed stdout/stderr pipes (`SIGPIPE`) and handles `SIGHUP` so interrupted deploys still stop failed containers and release the deploy lock; expires stale automatic deploy locks after `lock_timeout` (default `10m`) with ownership-checked release; and checks `gamal-proxy` when multiple active containers exist so stale cleanup never stops the serving container.

The configuration format still resembles Kamal's, and parts of the code remain
adapted from it; the [license](LICENSE) carries its copyright notice. gamal
does not track Kamal and does not aim to run Kamal projects unchanged.
