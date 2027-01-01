# Publish two existing Compose apps through one Jul gateway

For a single developer or homelab host: two apps already run under Docker
Compose, and Jul joins their network to publish them on one TLS port.

```text
client on the Docker host
  │ https://app-one.localhost:8443   https://app-two.localhost:8443
  │ https://localhost:9090 (Console, loopback only)
  ▼
jul (project jul-example-gateway) ── network jul-example-apps_default ──┬─ app-one:8080
                                                                        └─ app-two:8080
```

| Choice | This recipe |
| --- | --- |
| Client side | The Docker host; both ports are published on `127.0.0.1` |
| TLS | Ends at Jul, with a lab CA you generate; plain HTTP on the apps network |
| Upstreams | Explicit Compose service names; no Docker socket, labels or service discovery |
| Configuration authority | `file_owned`: [config/server.toml](config/server.toml) is the source of truth and the Console cannot change it |
| Persistent state | Volumes `jul-state` (effective-version key), `jul-cache` and `jul-log` |
| Certificates | Owned by your user in `generated/tls`; Jul reads them through a supplementary group |

## Requirements and pinned inputs

- Linux with Docker Engine (rootful, without user-namespace remapping), Docker
  Compose v2.23.1 or later, `openssl` and `curl`. Check with `docker compose
  version`: the app fixture uses inline `configs.content`, introduced in
  [Compose 2.23.1](https://docs.docker.com/reference/compose-file/configs/).
  Docker Desktop and rootless engines are not covered: their file ownership
  differs.
- Jul is built **from source** with the repository [Dockerfile](../../Dockerfile),
  whose base images are pinned by digest. No official image is published yet
  ([#446](https://github.com/victornife/jul/issues/446)). Check out the release
  or commit you want to run and record `git rev-parse HEAD`. To build another
  checkout with these files, set `JUL_SOURCE` to its path. This recipe has been
  run with Jul built from the `v2.5.0` tag
  (`67b7b46164f73e4500e9f0762ba0e0116a4041d2`).
- The stand-in apps use a digest-pinned BusyBox image.

The first build downloads Go modules and compiles Jul, which takes several
minutes. Behind a TLS-intercepting proxy, the build needs your proxy's CA.
The repository's `.dockerignore` excludes `examples/compose-gateway/generated/`
from the image build context; Jul receives the credentials it needs only at runtime.
If you use `JUL_SOURCE`, do not copy credentials into that checkout.

## Run it

All commands run in this directory.

```sh
./setup.sh                                        # lab CA, certificate, admin token
docker compose -f apps.compose.yaml up -d --wait  # the "existing" apps
docker compose --env-file generated/gateway.env build
docker compose --env-file generated/gateway.env run --rm --no-deps jul version-key init
docker compose --env-file generated/gateway.env up -d --wait
```

Run `version-key init` only on a new `jul-state` volume. The key keeps
[effective versions](../../docs/effective-versions.md) comparable across
restarts; if an established key disappears, restore it instead of creating
another.

Check both routes:

```sh
for app in app-one app-two; do
  curl --cacert generated/tls/ca.crt --resolve "$app.localhost:8443:127.0.0.1" \
    "https://$app.localhost:8443/"
done
```

Expected output is `app-one` then `app-two`. Any other host name gets `404`:

```sh
curl --cacert generated/tls/ca.crt -o /dev/null -w '%{http_code}\n' \
  -H 'Host: unknown.example' https://localhost:8443/
```

### Console

Open `https://localhost:9090` and sign in with the `JUL_ADMIN_TOKEN` value from
`generated/gateway.env`. Trust `generated/tls/ca.crt` in a dedicated lab
browser profile before connecting; remove that trust when you clean up.
Do not bypass certificate validation.

The admin listener is published on host loopback only. Containers on the apps
network can still connect to `jul:9090`, where TLS and the token protect it.
Do not share that network with workloads you would not let reach a login
prompt.

A read-only configuration mount makes startup log
`file-owned startup could not remove leftover managed-baseline artifacts`. It
is expected here: there are no such files to remove.

## Use your own apps

1. Set `JUL_APPS_NETWORK` to the network your apps already use
   (`docker network ls`; Compose names the default one `<project>_default`).
2. In `config/server.toml`, set each `server_names` entry to the public
   hostname clients will request (for example, `photos.localhost`). In the
   matching `[[upstreams]]` block, set `servers = ["<service name>:<container
   port>"]` (for example, `["photos:8080"]`). Keep `proxy_pass` pointing to
   the logical upstream `name`, or update both together if you rename it.
   The port is the one the app listens on inside its container, not a
   published host port. If
   two projects use the same service name, give each a distinct
   [network alias](https://docs.docker.com/reference/compose-file/services/#aliases).
3. Add the host names to the `subjectAltName` line in `setup.sh`, remove
   `generated/`, run `setup.sh` again and recreate Jul with
   `up -d --force-recreate jul`.
4. After editing the file, validate it and apply it by recreating Jul:

   ```sh
   docker compose --env-file generated/gateway.env run --rm --no-deps jul check --config /etc/jul/server.toml
   docker compose --env-file generated/gateway.env up -d --force-recreate --wait jul
   ```

Your apps do not need published ports. Remove any they have if clients using
the published host endpoints must reach them only through Jul. This does not
isolate the apps from the Linux Docker host itself: a process on that host
or a container attached to the shared network may still reach their bridge
addresses directly.

## Diagnose a route that fails

Start from the status code, then read `docker compose --env-file
generated/gateway.env logs jul`, which records each request's host, path and
status.

| Symptom | Check |
| --- | --- |
| `404` for a host you expect | The `Host` does not match any `server_names`, so the default block answered. Compare the `host=` field in the access log. |
| Wrong app answers | Compare `server_names` and each `proxy_pass` with its `[[upstreams]]` entry. The Console's Route tester shows the selected route without sending a request. |
| `502` | Jul selected the route but could not reach the app. The log has `proxy dial failed` with the cause, for example `no such host` when no container answers to the service name. Run `docker compose -f apps.compose.yaml ps` and confirm the service is running, is on the apps network, and listens on the configured port on all interfaces, not only `127.0.0.1`. |
| Jul is not healthy | `logs jul` names the cause: a missing version key, an unreadable certificate, or an invalid configuration. |

### Recreating an app

Stop an app and request it: Jul answers `502` while the service name has no
container, and the other app keeps working.

```sh
docker compose -f apps.compose.yaml rm -sf app-one
curl --cacert generated/tls/ca.crt --resolve app-one.localhost:8443:127.0.0.1 \
  -o /dev/null -w '%{http_code}\n' https://app-one.localhost:8443/
docker compose -f apps.compose.yaml up -d --wait app-one
```

Jul resolves the service name through Docker DNS when it opens a connection, so
the route recovers without a gateway change even if the container has a new IP
address. Repeat the request until it returns `app-one`. Requests in progress on
the old container fail.

### Recreating the gateway

`up -d --force-recreate jul` keeps the named volumes, so the effective-version
key, `serving_version` for unchanged configuration and the access-log file
survive. `down -v` deletes them.

## Automated check

`./smoke.sh` exercises this topology under unique project names and removes what
it created: routes, TLS trust, unpublished app ports, loopback-only Console,
health and readiness, an app recreation that forces a new IP address, and a
gateway recreation. It needs ports 18443 and 19090 (`JUL_HTTPS_PORT`,
`JUL_ADMIN_PORT` to change them). Set `JUL_SMOKE_IMAGE` to test an image you
already have instead of building one.

This is evidence for this topology built from source. It does not verify a
release package; see
[release-package verification](../../docs/deployment.md#release-package-evidence).

## Clean up

```sh
docker compose --env-file generated/gateway.env down -v
docker compose -f apps.compose.yaml down
docker image rm jul-compose-gateway:local
rm -rf generated
```
