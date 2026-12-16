---
description: Deploy sites and generate config templates from the command line.
category: reference
---

# CLI

The `tspages` binary includes subcommands for deploying sites and generating configuration
templates.

## Init

Generate an annotated `tspages.toml` template in the current directory:

```bash
tspages init [flags]
```

| Flag       | Description                                              |
| ---------- | -------------------------------------------------------- |
| `--server` | Generate a server config template instead of site config |

By default, `tspages init` writes a per-site deployment config template. Use `--server` for a
server-level config. The command refuses to overwrite an existing `tspages.toml`.

```bash
# Generate a site deployment config
tspages init

# Generate a server config
tspages init --server
```

## Deploy

The `tspages` binary doubles as a deploy client:

```bash
tspages deploy <path> <site> [flags]
```

`<path>` can be a directory (automatically zipped) or a file (ZIP, tar.gz, Markdown, etc.).

## Server discovery

The command finds the control plane automatically by querying the local Tailscale daemon for the
tailnet's DNS suffix and constructing `https://pages.<suffix>`. Override with:

- `--server URL` flag
- `TSPAGES_SERVER` environment variable

## Flags

| Flag            | Description                             |
| --------------- | --------------------------------------- |
| `--server`      | Control plane URL (overrides discovery) |
| `--no-activate` | Upload without switching live traffic   |
| `-m`            | Deployment comment (e.g. `-m "v2.1.0"`) |

In services mode, the CLI prints a warning when the site's Tailscale Service isn't serving yet
(pending approval, name held by an old device, or a failed service definition, with the error), or
when it couldn't confirm the approval yet, as right after the first deploy; check the site page
then. The deploy itself still succeeds and the exit code stays 0.

## Examples

```bash
# Deploy a build directory
tspages deploy ./dist my-site

# Deploy a single Markdown file
tspages deploy README.md notes

# Deploy without activating
tspages deploy ./dist staging --no-activate

# Deploy with a comment
tspages deploy ./dist my-site -m "fix broken nav links"

# Explicit server URL
tspages deploy ./dist my-site --server https://pages.my-tailnet.ts.net
```
