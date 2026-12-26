# seriesprune

> Working name. Pre-alpha: it shows what is used. Recommendations and generated config are not built yet.

A **read-only** analyzer for self-hosted Grafana Mimir and Prometheus. It works
out which metrics and labels nobody uses (from Grafana dashboards, ruler rules,
query logs and cardinality) and generates config that removes them safely:
OTel Collector processors and Prometheus Operator `metricRelabelings`,
delivered as a Git pull request.

It never writes to Grafana, Mimir or Loki.

## Try it

See what a single query uses:

```sh
make build
./bin/seriesprune analyze --query 'sum by (job) (rate(http_requests_total{code="500"}[5m]))'
```

```
METRIC               USED BY  LABELS USED
http_requests_total  1 query  code, job
```

See what your dashboards, alerts, rules and logged queries use, and how many
series each metric has:

```sh
export GRAFANA_TOKEN=...   # service account token with the Viewer role
./bin/seriesprune analyze \
  --grafana-url https://grafana.example.com \
  --mimir-url https://mimir.example.com/prometheus --tenant my-tenant \
  --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}'
```

Add `--sources` to list the dashboards and rules behind each metric. The token
must be able to see every dashboard: Grafana silently leaves out the others.

Mimir logs every query it runs. If those logs are in Loki, the `--loki-...`
options find metrics that people query by hand. All sources are optional.

## Quick start (development)

Requires Go 1.27, golangci-lint v2, Docker, kind, kubectl and helm.

```sh
make help          # list targets
make lint test     # what CI runs
make build         # -> bin/seriesprune
sudo make testbed-up    # local kind cluster: Mimir, Loki, Grafana, OTel Operator
make testbed-open       # reach Grafana and Mimir on localhost
sudo make testbed-down
```

## Verifying a release

Releases are signed with cosign keyless signing from the GitHub Actions release
workflow and ship an SBOM per archive.

```sh
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/djordjelakicevic/seriesprune/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

## Licence

Apache-2.0. See [`LICENSE`](LICENSE). Contributions use DCO sign-off; see
[`CONTRIBUTING.md`](CONTRIBUTING.md).
