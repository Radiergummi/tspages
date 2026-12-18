---
description: Server-level TOML config, environment variables, and Docker setup.
category: reference
---

# Configuration

tspages is configured via a TOML file (default: `tspages.toml`). Specify a different path with
`tspages -config /path/to/tspages.toml`.

The config file is optional: when it does not exist, tspages starts from defaults and environment
variables alone. Environment variables take precedence over the config file either way.

## Full reference

```toml
[tailscale]
hostname = "pages"                              # control plane tsnet hostname (default: "pages")
state_dir = "/var/lib/tspages"                  # tsnet state directory (default: "./state")
auth_key = ""                                   # reusable, tagged key; or set TS_AUTHKEY env var
capability = "tspages.mazetti.me/cap/pages"     # default; or set TSPAGES_CAPABILITY env
tags = []                                       # tags advertised by all tspages servers (default: none;
                                                # required when using an OAuth secret or services mode)
services = false                                # host private sites as Tailscale Services (default: false;
                                                # see Services mode)

[server]
data_dir = "/data"         # site storage root (default: "./data")
max_upload_mb = 500        # max upload size in MB (default: 500)
max_sites = 100            # max concurrent site servers (default: 100)
max_deployments = 10       # max deployments kept per site (default: 10)
log_level = "warn"         # "debug", "info", "warn", "error" (default: "warn")
health_addr = ":9091"      # local health check listener (default: off; see Telemetry)
hide_footer = false        # hide the admin UI footer (default: false)

[rate_limits]
mutate_rate = 2            # mutations per second (deploy, delete, config; default: 2)
mutate_burst = 5           # burst allowance (default: 5)
submit_rate = 5            # form submissions per second (default: 5)
submit_burst = 10          # burst allowance (default: 10)
query_rate = 5             # expensive reads per second (default: 5)
query_burst = 10           # burst allowance (default: 10)

# Server-wide defaults for per-site config. Deployments can override these
# via their own tspages.toml included in the archive.
[defaults]
public = false
spa_routing = false
html_extensions = false
analytics = true
directory_listing = false
index_page = "index.html"
not_found_page = "404.html"
trailing_slash = ""

[defaults.forms]
enabled = false                                 # accept form submissions (default: false)

[defaults.headers]
"/*" = { X-Frame-Options = "DENY" }
```

## Environment variables

Every `[tailscale]`, `[server]`, and simple `[defaults]` setting can be set via environment variables.
Environment variables take precedence over config file values (12-factor convention): a variable set
in the environment overrides the same field in `tspages.toml`, and unset variables fall back to the
file, then to the default. Structured `[defaults]` values -- `headers`, `redirects`, `forms`, and
webhook settings -- remain config-file only.

The official Docker image sets `TSPAGES_HEALTH_ADDR=":9091"` because its `HEALTHCHECK` probes
that port, so `server.health_addr` in a config file has no effect there.

| Variable                             | Overrides                    | Notes                          |
| ------------------------------------ | ---------------------------- | ------------------------------ |
| `TS_AUTHKEY`                         | `tailscale.auth_key`         | Reusable, tagged auth key      |
| `TSPAGES_HOSTNAME`                   | `tailscale.hostname`         | Control plane tsnet hostname   |
| `TSPAGES_STATE_DIR`                  | `tailscale.state_dir`        | tsnet state directory          |
| `TSPAGES_CAPABILITY`                 | `tailscale.capability`       | Capability name for grants     |
| `TSPAGES_TAGS`                       | `tailscale.tags`             | Comma-separated tags           |
| `TSPAGES_SERVICES`                   | `tailscale.services`         | `true`/`false`; needs tags     |
| `TSPAGES_DATA_DIR`                   | `server.data_dir`            | Site storage root              |
| `TSPAGES_MAX_UPLOAD_MB`              | `server.max_upload_mb`       | Max upload size in MB          |
| `TSPAGES_MAX_SITES`                  | `server.max_sites`           | Max concurrent site servers    |
| `TSPAGES_MAX_DEPLOYMENTS`            | `server.max_deployments`     | Deployments kept per site      |
| `TSPAGES_LOG_LEVEL`                  | `server.log_level`           | Log verbosity level            |
| `TSPAGES_HEALTH_ADDR`                | `server.health_addr`         | Local health check listener    |
| `TSPAGES_HIDE_FOOTER`                | `server.hide_footer`         | Hide the admin UI footer       |
| `TSPAGES_DEFAULTS_PUBLIC`            | `defaults.public`            | `true`/`false`                 |
| `TSPAGES_DEFAULTS_SPA_ROUTING`       | `defaults.spa_routing`       | `true`/`false`                 |
| `TSPAGES_DEFAULTS_HTML_EXTENSIONS`   | `defaults.html_extensions`   | `true`/`false`                 |
| `TSPAGES_DEFAULTS_ANALYTICS`         | `defaults.analytics`          | `true`/`false`                 |
| `TSPAGES_DEFAULTS_DIRECTORY_LISTING` | `defaults.directory_listing` | `true`/`false`                 |
| `TSPAGES_DEFAULTS_INDEX_PAGE`        | `defaults.index_page`        | Path relative to the site root |
| `TSPAGES_DEFAULTS_NOT_FOUND_PAGE`    | `defaults.not_found_page`    | Path relative to the site root |
| `TSPAGES_DEFAULTS_TRAILING_SLASH`    | `defaults.trailing_slash`    | `add`/`remove`                  |
| `TSPAGES_SERVER`                     | --                           | Used by the CLI deploy command |

## Rate Limits

tspages applies per-user token bucket rate limiting in three tiers. Each tier has a sustained rate
(requests per second) and a burst allowance. Set a rate to `0` to disable that tier entirely.

```toml
[rate_limits]
mutate_rate = 2          # deploys, deletes, config changes (default: 2/s)
mutate_burst = 5         # (default: 5)
submit_rate = 5          # per-site form submissions (default: 5/s)
submit_burst = 10        # (default: 10)
query_rate = 5           # analytics aggregation, CSV export (default: 5/s)
query_burst = 10         # (default: 10)
```

| Variable                      | Overrides                  | Default |
| ----------------------------- | -------------------------- | ------- |
| `TSPAGES_RATE_MUTATE_RATE`    | `rate_limits.mutate_rate`  | 2       |
| `TSPAGES_RATE_MUTATE_BURST`   | `rate_limits.mutate_burst` | 5       |
| `TSPAGES_RATE_SUBMIT_RATE`    | `rate_limits.submit_rate`  | 5       |
| `TSPAGES_RATE_SUBMIT_BURST`   | `rate_limits.submit_burst` | 10      |
| `TSPAGES_RATE_QUERY_RATE`     | `rate_limits.query_rate`   | 5       |
| `TSPAGES_RATE_QUERY_BURST`    | `rate_limits.query_burst`  | 10      |

Rate limiting runs after authentication, so authenticated users are keyed by their Tailscale login
name. Anonymous requests on public Funnel sites are keyed by remote IP address.

## OAuth client authentication

A Tailscale OAuth client secret can be used directly as the auth key: tsnet (tspages' embedded
Tailscale runtime) exchanges the secret for a short-lived API token and mints a per-registration
auth key natively. Every server registration mints its own key at registration time, so keys
never outlive their use and never need rolling or persistence.

```toml
[tailscale]
tags = ["tag:pages"]
auth_key = "tskey-client-..."        # or set TS_AUTHKEY
```

Two things to know:

- **`tailscale.tags`** (env `TSPAGES_TAGS`, comma-separated) is advertised by every tspages server
  and applied to the keys tsnet mints, so a single set of grants targeting the tag (e.g.
  `dst: ["tag:pages"]`) covers the control plane and every site. It defaults to no tags and is
  required when using an OAuth secret: Tailscale cannot register OAuth devices without them, so
  tspages refuses to start with an untagged OAuth secret.
- **`ephemeral=false` is merged in automatically.** tsnet's OAuth handling defaults to ephemeral
  nodes -- servers that get reaped after going offline -- so `?ephemeral=false` is merged into the
  secret's query parameters unless it sets `ephemeral` itself. Pre-authorization depends on your
  tailnet's device-approval policy and stays your choice: add `?preauthorized=true` (Tailscale's
  documented syntax) if your tailnet requires approval. Without it on such a tailnet, tspages
  starts but never begins listening: the control plane's device waits in the admin console for
  approval, and so does every site's device after it.

## Services mode

By default every site is its own tailnet device. With `tailscale.services = true` (env
`TSPAGES_SERVICES`), private sites are instead served as [Tailscale Services][svc] named
`svc:<site>` by the control plane device, so the tailnet holds one device instead of one per site.
Public sites keep their own device, since Funnel needs one.

```toml
[tailscale]
tags = ["tag:pages"]
auth_key = "tskey-client-..."
services = true
```

[svc]: https://tailscale.com/kb/1552/tailscale-services

`tailscale.tags` is required: tspages refuses to start in services mode without it. Each service
is tagged with them.

Things to know before turning it on:

- **Limit.** Tailscale allows 10 services per tailnet by default, on every plan. That is about 10
  private sites, minus any services you already use.
- **Clients.** Tailscale clients need v1.94 or later to reach a service. On v1.86 to v1.93, they
  need `--accept-routes`.
- **Approval.** Each service host must be approved. Approve it in the admin console, or let
  `autoApprovers` do it (see Policy below). Until then the site shows "Service pending approval" and
  gets no traffic.
- **Health checks.** The site health endpoint reports `status: ok` for a running service site even
  when its `hosting` is `pending` or `name-taken` and it gets no traffic. Monitors should check
  `hosting` too (see [Telemetry](telemetry)).
- **Names.** A private site can't have the control plane's name (`tailscale.hostname`), since the
  control plane's device holds it. Such a site shows the error and serves nothing until you rename
  one of them.

### OAuth scopes

With an OAuth client secret as `auth_key`, tspages manages the service definitions and removes old
devices for you. The client needs these scopes:

| Scope          | Used for                                                       |
| -------------- | -------------------------------------------------------------- |
| `auth_keys`    | tsnet registering the control plane (see above)                |
| `services`     | Creating and deleting service definitions, reading approval    |
| `devices:core` | Deleting the old devices of sites that become services         |

If your tailnet requires device approval, add `?preauthorized=true` to the secret (see
[OAuth client authentication](#oauth-client-authentication)), or approve the control plane's
device by hand; tspages defines no service before that device is approved.

Without the `services` scope the Tailscale API answers 404 for every service call, and tspages
reports the missing scope as the site's hosting error. With an auth key instead of an OAuth
secret, tspages can't call the API at all: define `svc:<site>` by hand (ports `tcp:443` and
`tcp:80`, your tags) and delete old site devices by hand.

tspages marks the services it creates with the comment `managed-by: tspages (<hostname>, <node ID>)`,
where `<hostname>` is the control plane's `tailscale.hostname` and `<node ID>` is the stable ID of
its device (shown in the admin console as the device's ID). The node ID tells apart two tspages
instances that are configured with the same hostname. tspages only changes or deletes services
with its own comment. If `svc:<site>` already exists without it (defined by hand, by another
tspages instance, or before the control plane was renamed or registered anew), the site shows an
error naming the service; tspages doesn't offer to host that service, so the site gets no traffic.
Delete the service in the admin console, or rename the site; the site starts on its next deploy or
config change. When you switch from an auth key to an OAuth secret, delete the services you
defined by hand, or set their comment to the one the error names.

If a service that tspages created is deleted in the admin console, the site shows an error saying
the service is not defined, and tspages creates it again on the site's next deploy or config
change.

A site whose config can't be read doesn't start in services mode, and a running site keeps
running as it is: taking it for private would replace a public site's device with a service.

### Policy

A service needs a network grant to the service, plus the app grant on the host's tag. The
app grant must target the host's tag (no `ip`); a grant with `dst: ["svc:<site>"]` and `app` does not
deliver the capability. See [Authorization](authorization).

```json
{
  "grants": [
    {
      "src": ["autogroup:member"],
      "dst": ["svc:docs"],
      "ip": ["tcp:80", "tcp:443"]
    },
    {
      "src": ["autogroup:member"],
      "dst": ["tag:pages"],
      "app": { "tspages.mazetti.me/cap/pages": [{ "access": "view" }] }
    }
  ],
  "autoApprovers": {
    "services": { "svc:docs": ["tag:pages"] }
  }
}
```

The first grant lets users reach the service on ports 80 (redirect to HTTPS) and 443. The second
is the usual app grant on the host's tag, with no `ip`. Add one `svc:<site>` grant and one
`autoApprovers.services` entry per site, or approve each host by hand in the admin console.

### Migrating to services mode

When a site starts as a service, tspages deletes the site's old device, because Tailscale won't
create `svc:<site>` while a device with that name exists (409). Logging the device out doesn't free
the name. Until the device is gone, the site shows "Name held by an old device". tspages deletes
the device only once the service is defined, or when the device is what keeps it from being
defined. If the control plane can't serve the site (for example because it has no tags), or the
service can't be defined for another reason (a missing `services` scope, the service limit, a
service someone else defined), tspages leaves the old device and its state alone and reports the
error instead.

tspages deletes only the device that the site's own tsnet state (`<state_dir>/sites/<site>`) is
logged in as, never a device it finds by name, and never the control plane. A site whose state
never logged in has no device to delete. If deleting fails (no `devices:core` scope, for example),
tspages logs which device to delete in the admin console and keeps the site's state; once you have,
the site starts serving on its next deploy or restart.

### Turning services mode off

With API access, tspages deletes the `svc:<site>` definitions it created for its own sites (those
with its comment) on the next start, and the sites come back as devices. Without API
access, delete `svc:<site>` in the admin console and remove `<state_dir>/services/<site>`. Until
then the site stays stopped (its health shows it stopped), and tspages logs which definition to
delete.

The same holds for a single site that you make public while services mode stays on: its service
must be gone before its device starts, or the device would register under another name such as
`<site>-1`. Without API access, or when deleting the service fails, the site stays stopped until
you have deleted `svc:<site>` and removed `<state_dir>/services/<site>`.

## Docker

When running with Docker, the default paths work with volume mounts:

```bash
docker run -d \
  -v tspages-state:/state \
  -v tspages-data:/data \
  -e TS_AUTHKEY=tskey-auth-... \
  ghcr.io/radiergummi/tspages:latest
```

You can mount a config file if you need custom settings:

```bash
docker run -d \
  -v tspages-state:/state \
  -v tspages-data:/data \
  -v ./tspages.toml:/etc/tspages.toml:ro \
  -e TS_AUTHKEY=tskey-auth-... \
  ghcr.io/radiergummi/tspages:latest -config /etc/tspages.toml
```

The image runs as the unprivileged user `tspages` (UID 10001). New volumes get the right owner
automatically. Bind mounts, and volumes created by earlier images (which ran as root), must be
writable by UID 10001:

```bash
docker run --rm --user root -v tspages-state:/state -v tspages-data:/data \
  --entrypoint chown ghcr.io/radiergummi/tspages:latest -R 10001:10001 /state /data
```

## Local development

To work on the admin frontend with hot reloading:

```bash
# Terminal 1: Vite dev server
npx vite

# Terminal 2: Go server with dev mode
go run ./cmd/tspages -dev
```

Open http://localhost:8080 in your browser. The `-dev` flag:

- Serves CSS/JS from the Vite dev server with hot module replacement
- Re-parses Go templates from disk on every request (refresh to see changes)
- Provides a localhost listener with mock admin auth (no Tailscale required to browse the UI)

The tsnet control plane still starts normally alongside the dev server. Production builds use
`npx vite build`, which outputs to `internal/admin/assets/dist/` (embedded at compile time).

## Security notes

- **Archive extraction** rejects path traversal (zip-slip and tar equivalents), symlinks, hardlinks,
  and enforces size limits on both compressed and decompressed content
- **Site names** must be valid DNS labels (lowercase alphanumeric and hyphens, max 63 characters)
- **Auth** uses the local Tailscale daemon's WhoIs -- identity is verified by Tailscale, not
  forgeable by the remote peer
- **Deployments** are atomic: files are fully written before the `current` symlink is swapped
- **State directory** (`state_dir`) should be `0700` -- it contains the node key and certificates
