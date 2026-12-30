<img src="assets/logo.svg" width="120" alt="Logo: pruning shears cutting an unused line out of a chart">

# seriesprune

A **read-only** analyzer for self-hosted Prometheus, Thanos and Grafana Mimir. It works
out which metrics and labels nobody uses (from Grafana dashboards, rules,
query logs and series counts) and generates config that removes them safely:
OTel Collector processors, Prometheus Operator `metricRelabelings` or Prometheus
`metric_relabel_configs`, ready for review in Git.

It never writes to Grafana, Mimir, Prometheus, Thanos or Loki. It changes a file of
yours only if you ask for it with `--write`, and committing that is up to you.

> This is a young project. Until version 1.0, options and the report can change.
> Read what it recommends before you apply it.

A part of a report, from a small test cluster with public dashboards:

> | Recommendation | Count | Series saved |
> | --- | --- | --- |
> | Drop metrics that nothing uses | 1590 | 13671 (80.3%) |
> | Remove labels that no query needs | 8 | 17 (0.1%) |
> | Remove recording rules whose result nothing uses | 8 | 59 (0.3%) |
>
> | Metric to drop | Series saved | Note |
> | --- | --- | --- |
> | `container_memory_failures_total` | 312 (1.8%) | |
> | `cortex_request_message_bytes` | 234 (1.4%) | `_bucket`, `_count`, `_sum` |
> | `cortex_request_duration_seconds` | 197 (1.2%) | only `_bucket`, `_sum`; must stay: `_count` |
>
> | Metric | Remove label | Series | Labels that are needed | Used by |
> | --- | --- | --- | --- | --- |
> | `rest_client_requests_total` | `method` | 9 → 6 | `code`, `instance`, `job`, `metrics_path` | dashboard “Kubernetes / Kubelet”, 4 more |

The share is this high because that cluster has no dashboards for most of what
it scrapes. Expect less from yours.

## Requirements

| What | Needed for | Details |
| --- | --- | --- |
| Prometheus | rules, series counts and all recommendations, **or** use Thanos or Mimir | Nothing to turn on. Tested with 3.17 and 2.55. |
| Grafana Mimir | the same, instead of Prometheus | Turn on `cardinality_analysis_enabled` in Mimir's `limits`; it is off by default. Tested with 3.2.7. |
| Thanos | the same, instead of Prometheus | The address of the query frontend or the Querier. Tested with 0.42.5, with sidecars and a Ruler; not with Receive or object storage. |
| Grafana | dashboards and alerts | A service account token with the Viewer role. |
| A query log | optional: queries that are in no dashboard or rule | See [Query log](#query-log). For Mimir: `query_stats_enabled` (on by default), and its logs in Loki in the default format. Mimir's JSON logs can't be read yet. |
| OpenTelemetry Collector **0.146** or newer | generated config that drops metrics | A build with the `filter` and `transform` processors, such as `contrib` or `k8s`. |
| OpenTelemetry Collector **0.160** or newer | generated config that also removes labels | It uses `shared_cache` of the transform processor, which the collector still calls **experimental**: a later version may change it. |
| Prometheus Operator | `generate --for servicemonitor` | ServiceMonitors or PodMonitors, read by the Prometheus Operator or by the OpenTelemetry Target Allocator. |

The generated collector config is tested in CI with version 0.162, and was also
tried with 0.160 and 0.167. After adding it to your own config, check that with
`otelcol validate --config <file>` before you roll it out.

## Install

Download the archive for your system from the
[releases](https://github.com/djordjelakicevic/seriesprune/releases) and unpack
it: it is a single program without dependencies. [Verifying a release](#verifying-a-release)
shows how to check it. Or build it with Go 1.27 or newer:

```sh
go install github.com/djordjelakicevic/seriesprune/cmd/seriesprune@latest
```

To enable tab completion for comamnds, options, and option values, load the script from `seriesprune completion` (`bash`, `zsh`, `fish`, `powershell`), like --

```sh
source <(seriesprune completion bash)
source <(seriesprune completion zsh)
```

## Try it

See what a single query uses:

```sh
seriesprune analyze --query 'sum by (job) (rate(http_requests_total{code="500"}[5m]))'
```

```
METRIC               USED BY  LABELS USED
http_requests_total  1 query  code, job
```

`--format json` writes the result as a JSON list instead, for scripts.
`--format table` is the default. `--unused` works with both formats.

See which metrics your dashboards, alerts, rules and logged queries use, and
which ones nothing uses. The metrics with the most series come first:

```sh
export GRAFANA_TOKEN=...   # service account token with the Viewer role
seriesprune analyze \
  --grafana-url https://grafana.example.com \
  --mimir-url https://mimir.example.com/prometheus --tenant my-tenant \
  --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}'
```

With a Prometheus instead of Mimir:

```sh
seriesprune analyze \
  --grafana-url https://grafana.example.com \
  --prometheus-url https://prometheus.example.com --query-log query.log
```

```
METRIC                                 SERIES  USED BY                            LABELS USED
http_request_duration_seconds_bucket   4200    nothing                            -
http_requests_total                    350     2 dashboards, 1 rule               code, job
process_open_fds                       12      other queries                      job
```

- `--unused` lists only the metrics that nothing uses.
- `--sources` lists the dashboards, rules and alerts behind each metric.

All sources are optional, but "nothing" only means nothing *that was read*:

- The Grafana token must be able to see every dashboard. Grafana silently
  leaves out the others.
- The query log should cover at least a month.
- Queries that can read any metric, such as `count({__name__=~".+"})`, don't
  count as use. They are listed as warnings. For `{job="api"}`, the server is
  asked which metrics that job has.

### Query log

It shows use that is in no dashboard, rule or alert, such as queries typed by
hand. They are listed as "other queries".

- **Mimir** logs every query it runs. Read those logs from Loki with
  `--loki-url` and `--loki-selector`.
- **Prometheus** doesn't log queries until you set `query_log_file` in the
  `global` part of its config (`queryLogFile` in the Prometheus Operator). Then
  either give the file with `--query-log`, or let it write to `/dev/stdout`,
  collect that in Loki and use the `--loki-...` options.
- **Thanos** logs queries in its query frontend, if that runs with
  `--query-frontend.log-queries-longer-than=-1s`: less than 0 means every query,
  not only slow ones. Read those logs from Loki, in the default format. Grafana
  has to use the query frontend too, not the Querier behind it.
- Prometheus logs the queries of rules too, so the log grows fast, and
  Prometheus never shortens it. In Kubernetes, `kubectl logs` only shows the
  newest part, often less than an hour. Use Loki there.
- If several Prometheus replicas answer queries, read the logs of all of them:
  `--query-log` can be repeated.
- Rotated logs that are compressed with gzip, such as `query.log.1.gz`, can be
  given as they are. They are recognized by their content, not by their name.
- Queries that are marked with the label `__ignore_usage__` don't count as use.
  `mimirtool analyze` marks its queries like this, because it runs one for every
  metric.

### What can't be seen from a Prometheus

Prometheus is often not the only place where its metrics are used. `analyze` and
`recommend` warn if it sends them on (`remote_write`), or if Thanos or another
Prometheus read from it in the last day; the latter is only known if the
Prometheus scrapes itself. Rules that run in Thanos are not known either. If you
have Thanos, use `--thanos-url` instead, see below.

### With Thanos

Use `--thanos-url` instead of `--prometheus-url`. It is the address that Grafana
uses too: the query frontend, or the Querier if you have none.

```sh
seriesprune analyze \
  --grafana-url https://grafana.example.com \
  --thanos-url https://thanos.example.com \
  --loki-url https://loki.example.com --loki-selector '{app="thanos-query-frontend"}'
```

- If a server behind Thanos doesn't answer, seriesprune stops, because rules or
  metrics could be missing. But **Thanos forgets a server that is down for some
  time**. So look at the number of Rulers and other servers that is printed: is
  it what you expect?
- Series are counted in every replica, because each of them is stored. Two
  Prometheus replicas have twice as many as you see in Grafana.
- External labels, such as `cluster` and `replica`, are never recommended for
  removal. They are not on the metrics yet when these are scraped.
- The config belongs in every Prometheus or collector that scrapes the metric.
- Queries that people send straight to a Prometheus behind Thanos are not known.
  If they do that, run `analyze` with that Prometheus and its query log too.

## Get recommendations

`recommend` takes the same options and writes a report of what to remove, why,
and how many active series that saves:

```sh
seriesprune recommend \
  --grafana-url https://grafana.example.com \
  --mimir-url https://mimir.example.com/prometheus --tenant my-tenant \
  --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}' > report.md
```

For Prometheus or Thanos, use the same options as above.

| Recommendation | When |
| --- | --- |
| Drop a metric | Nothing uses it. For a histogram this can be a part, such as the buckets. |
| Remove a label | No query needs it, and adding up the series that differ in it changes no result. None of those sums would have fallen without a restart in the last 6 hours. |
| Remove a recording rule | Nothing uses the metric that it makes. |

The report also lists what it does *not* recommend, with the reason: labels of
gauges, labels that need adding up across targets such as pods, and metrics that
can't be dropped at scrape time.

A metric that is only used once a year, for example by a yearly report, can look
unused. Protect it with `--keep`:

```sh
seriesprune recommend ... --keep yearly_report_runs_total --keep 'billing_.*'
```

Such a metric is not changed at all: it keeps its labels too. Like in PromQL, a
regular expression has to fit the whole name. For a histogram, the name without
`_bucket` means all of its parts.

- `--format json` writes the same for programs.
- `--price` adds what that saves in money, see below.
- If a dashboard, rule or alert can read any metric, for example through a
  variable, nothing is recommended until you have looked at it and passed its
  title to `--ignore-unnamed`.
- To count series, `recommend` runs `count` queries, at most four at a time. They
  don't count as use.
- It reads what is there now. A metric for a yearly report, or a query that ran
  before the query log starts, is not known. Use `--keep` for those.

### Savings in money

Give what you pay for 1,000 active series per month, and the report shows what
the recommendations save:

```sh
seriesprune recommend ... --price 13 --currency USD > report.md
```

Some public list prices for 1,000 series and month, seen on 2026-12-26. They
depend on how often you scrape, because the services charge for samples:

| Service | every 60 s | every 30 s | every 15 s | Price list |
| --- | --- | --- | --- | --- |
| Grafana Cloud Metrics (Pro) | $6.50 | $13.00 | $26.00 | [$6.50 per 1,000 series](https://grafana.com/pricing/) with [one sample per minute](https://grafana.com/docs/grafana-cloud/platform/cost-management-and-billing/analyze-costs/reduce-costs/metrics-costs/adjust-data-points-per-minute/) |
| Amazon Managed Service for Prometheus | $3.89 | $7.78 | $15.55 | [$0.90 per 10 million samples](https://aws.amazon.com/prometheus/pricing/) |
| Google Cloud Managed Service for Prometheus | $2.59 | $5.18 | $10.37 | [$0.06 per million samples](https://cloud.google.com/products/observability/pricing) |

- These are the prices of the first tier, for sending samples only, with 30 days
  per month. Free amounts, discounts, storage and queries are not included. Your
  own bill is always better: divide it by the number of active series, times
  1,000.
- **If you run Mimir, Thanos or Prometheus yourself**, nobody charges per series. You can
  use the same sum: what the machines and disks for it cost per month, divided
  by the active series, times 1,000. But fewer series only save money once you
  run smaller or fewer machines.

## Generate config

`generate` turns the report into config. It prints it, or changes a file that you
have.

```sh
seriesprune recommend ... --format json > report.json   # options as above
```

If you don't want one of the recommendations, delete its whole entry in
`drop_metrics` or `drop_labels`. Then use **one** of these:

**OpenTelemetry Collector**: processors that drop metrics and remove labels.
Removing labels needs version 0.160 or newer, the rest 0.146 (see
[Requirements](#requirements)).

```sh
seriesprune generate report.json --for otel-collector > seriesprune.yaml
```

- They belong in the collector that *scrapes* the metrics, before `batch`. Only
  there are all series of a target together, so that they can be added up.
- The comment at the top of the file says how to add them to the pipeline.
- **Metrics that programs push (OTLP)** are not covered yet. The processors can
  run in such a pipeline, but they look for the names in the report. A metric
  that is pushed as `http.server.request.duration` is stored under another name,
  such as `http_server_request_duration_seconds`, so it doesn't match and stays.
  Dropping works for pushed metrics that have the same name in both places.
  Don't use the label part (`transform/seriesprune`) for pushed metrics, or in a
  gateway behind other collectors: there, the series of a target can arrive in
  separate parts, and the sums would be wrong.

Or let `--write` put them into your own file. That is the file in your Git
repository, never anything in the cluster:

```sh
seriesprune generate report.json --for otel-collector --write collector.yaml
git diff
```

| Your setup | The file to give |
| --- | --- |
| Plain collector config | the config file |
| OpenTelemetry Operator, also with Kustomize | the file with `kind: OpenTelemetryCollector` (the base, or a patch that has the whole pipeline) |
| Official Helm chart | your values file. It must have the metrics pipeline with its `processors` list, because a list in the values replaces the chart's own |
| ConfigMap | the file with the ConfigMap; the config is the text after `\|` |

- It adds the processors, and their names to every metrics pipeline with a
  `prometheus` receiver. The rest of the file stays exactly as it is, with
  comments and formatting. If that isn't possible, it changes nothing and says why.
- Run it again with every new report. What it removed before stays removed. To
  get a metric or label back, delete its lines from the processors.
- It doesn't commit. To make a pull request of it, for example on GitHub:

  ```sh
  git switch -c drop-unused-metrics
  git commit -am "Drop metrics that nothing uses"
  git push -u origin drop-unused-metrics
  gh pr create --fill
  ```

**Prometheus Operator**: `metricRelabelings` for ServiceMonitors and
PodMonitors, one part per job. The job of a PodMonitor is usually called
`namespace/name`, after the PodMonitor. This also works for ServiceMonitors that the
OpenTelemetry Target Allocator reads.

```sh
seriesprune generate report.json --for servicemonitor \
  --mimir-url https://mimir.example.com/prometheus --tenant my-tenant > relabelings.yaml
```

**Prometheus with its own config file**: the same as `metric_relabel_configs`,
for the `scrape_configs`.

```sh
seriesprune generate report.json --for prometheus \
  --prometheus-url https://prometheus.example.com > relabelings.yaml
```

- Both only drop metrics. Removing labels needs adding up, which relabeling
  can't do.

Good to know:

- Once the config is applied, new reports no longer list what it removed. If you
  copy the config by hand, add new entries to the old ones instead of replacing
  them. `--write` does that for you.
- Histograms are dropped as a whole, or lose their buckets if only the count or
  the sum is in use. An unused count or sum stays if the rest is in use.
- If the Target Allocator reads your monitors, dropped buckets leave one behind:
  the collector always adds the bucket `+Inf` itself, with the same value as the
  count. New reports list it again; there is nothing more to do.
- Metrics whose labels are removed get the time at which they were scraped,
  even if the program sent a time of its own.
- When a target goes away, the last value of such a metric stays visible for up
  to five minutes.

## How is this different from...

As their own documentation described them on 2026-12-27; we haven't compared
results.

| Tool | What it does | What is different here |
| --- | --- | --- |
| [mimirtool analyze](https://grafana.com/docs/mimir/latest/manage/tools/mimirtool/#analyze) | Lists the metrics that Grafana dashboards and rules use, and the ones in Mimir or Prometheus that they don't | Also reads the query log, works per label, and writes config |
| [Cardamon](https://github.com/dominikhei/cardamon) | Finds unused metrics from dashboards, rules and Prometheus' query log. Has a web page, makes drop rules | Also reads Mimir's rules and query log, removes labels, and writes config for the OpenTelemetry Collector. No web page |
| [wallflower](https://github.com/mateusgetulio/wallflower) | Finds unused metrics from dashboards and rules of Prometheus or Mimir, and labels with very many values. Has an HTML report and a check for CI, makes drop rules and collector config | Also reads the query log. Recommends a label only if no query found needs it, and then adds the series up instead of just deleting the label |
| [metrics-usage](https://github.com/perses/metrics-usage) | A server with an API that says where each metric is used | Recommends what to remove, and writes config |
| [Adaptive Metrics](https://grafana.com/docs/grafana-cloud/observe-and-act/adaptive-telemetry/adaptive-metrics/) | Does this in Grafana Cloud, and also adds up across pods | For Prometheus, Thanos and Mimir that you run yourself. Labels such as `pod` are only reported |

## Contributing

Contributions are welcome, also from people who are new to Go or to Prometheus.
[`CONTRIBUTING.md`](CONTRIBUTING.md) says how to set up and test,
[`ARCHITECTURE.md`](ARCHITECTURE.md) how the program works, and the
[good first issues](https://github.com/djordjelakicevic/seriesprune/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22)
are a place to start.

```sh
make help          # list targets
make lint test     # what CI runs
make test-collector     # generated config in a real OpenTelemetry Collector
make build         # -> bin/seriesprune
sudo make testbed-up    # local kind cluster: Mimir, Prometheus, Loki, Grafana, OTel Operator
make testbed-open       # reach Grafana, Mimir and Prometheus on localhost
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
