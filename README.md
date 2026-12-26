# seriesprune

> Working name. Pre-alpha: it shows which metrics are used, recommends what to drop, and generates the config for it. Opening a pull request with that config is not built yet.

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
- Queries that can read any metric, such as `count({__name__=~".+"})`, don't
  count as use. They are listed as warnings. For `{job="api"}`, Mimir is asked
  which metrics that job has.

## Get recommendations

`recommend` takes the same options and writes a report of what to remove, why,
and how many active series that saves:

```sh
./bin/seriesprune recommend \
  --grafana-url https://grafana.example.com \
  --mimir-url https://mimir.example.com/prometheus --tenant my-tenant \
  --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}' > report.md
```

| Recommendation | When |
| --- | --- |
| Drop a metric | Nothing uses it. For a histogram this can be a part, such as the buckets. |
| Remove a label | No query needs it, and adding up the series that differ in it changes no result. None of those sums would have fallen without a restart in the last 6 hours. |
| Remove a recording rule | Nothing uses the metric that it makes. |

The report also lists what it does *not* recommend, with the reason: labels of
gauges, labels that need adding up across targets such as pods, and metrics that
can't be dropped at scrape time.

- `--format json` writes the same for programs.
- If a dashboard, rule or alert can read any metric, for example through a
  variable, nothing is recommended until you have looked at it and passed its
  title to `--ignore-unnamed`.
- To count series, `recommend` runs `count` queries in Mimir, at most four at a
  time.
- It reads what is there now. A metric for a yearly report, or a query that ran
  before the query log starts, is not known.

## Generate config

`generate` turns the report into config. It only prints it; adding it to your
setup is up to you.

```sh
./bin/seriesprune recommend ... --format json > report.json   # options as above
```

If you don't want one of the recommendations, delete its whole entry in
`drop_metrics` or `drop_labels`. Then use **one** of these two:

**OpenTelemetry Collector**: processors that drop metrics and remove labels.
Removing labels needs version 0.160 or newer, the rest 0.146.

```sh
./bin/seriesprune generate report.json --for otel-collector > seriesprune.yaml
```

- They belong in the collector that *scrapes* the metrics, before `batch`. Only
  there are all series of a target together, so that they can be added up.
- The comment at the top of the file says how to add them to the pipeline.

**Prometheus Operator**: `metricRelabelings` for ServiceMonitors and
PodMonitors, one part per job. This also works for ServiceMonitors that the
OpenTelemetry Target Allocator reads.

```sh
./bin/seriesprune generate report.json --for servicemonitor \
  --mimir-url https://mimir.example.com/prometheus --tenant my-tenant > relabelings.yaml
```

- They only drop metrics. Removing labels needs adding up, which relabeling
  can't do.

Good to know:

- Histograms are dropped as a whole, or lose their buckets if only the count or
  the sum is in use. An unused count or sum stays if the rest is in use.
- Metrics whose labels are removed get the time at which they were scraped,
  even if the program sent a time of its own.
- When a target goes away, the last value of such a metric stays visible for up
  to five minutes.

## Quick start (development)

Requires Go 1.27, golangci-lint v2, Docker, kind, kubectl and helm.

```sh
make help          # list targets
make lint test     # what CI runs
make test-collector     # generated config in a real OpenTelemetry Collector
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
