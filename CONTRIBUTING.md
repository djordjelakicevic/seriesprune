# Contributing

## Sign your commits (DCO)

This project uses the [Developer Certificate of Origin](https://developercertificate.org/)
instead of a CLA. Every commit needs a `Signed-off-by` line:

```sh
git commit -s -m "feat: ..."
```

## Before opening a PR

```sh
make lint test
```

## Rules that are not up for debate

- Read-only against Grafana, Mimir and Loki. The only writes are local files and a Git PR.
- No secrets in config, fixtures, logs or error messages.
- No code copied from grafana/mimir (mimirtool is AGPL-3.0). Reimplement from the public HTTP APIs.
- New dependencies must be Apache-2.0, MIT or BSD (`make licenses`).
- Fixtures are synthetic or come from public mixins. No real hostnames, dashboards or configs.
