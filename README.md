# seriesprune

> Working name. Pre-alpha: it shows which metrics are used and which are not. Recommendations and generated config are not built yet.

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

See which metrics your dashboards, alerts, rules and logged queries use, and
which ones nothing uses. The metrics with the most series come first:

```sh
export GRAFANA_TOKEN=...   # service account token with the Viewer role
./bin/seriesprune analyze \
  --grafana-url https://grafana.example.com \
  --mimir-url https://mimir.example.com/prometheus --tenant my-tenant \
  --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}'
```

```
METRIC                                 SERIES  USED BY                            LABELS USED
http_request_duration_seconds_bucket   4200    nothing                            -
http_requests_total                    350     2 dashboards, 1 rule               code, job
process_open_fds                       12      other queries                      job
```

- `--unused` lists only the metrics that nothing uses.
- `--sources` lists the dashboards, rules and alerts behind each metric.

Mimir logs every query it runs. If those logs are in Loki, the `--loki-...`
options find use that no dashboard shows. "Other queries" are logged queries
that are in no dashboard, rule or alert, such as those typed by hand.

All sources are optional, but "nothing" only means nothing *that was read*:

- The Grafana token must be able to see every dashboard. Grafana silently
  leaves out the others.
- The query log should cover at least a month.
- Queries that don't name a metric, such as `count({__name__=~".+"})` or
  `{job="api"}`, don't count as use. They are listed as warnings.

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
