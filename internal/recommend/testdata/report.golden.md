# What can be removed from Mimir

2026-01-02. Looked for use in 9 dashboards, 0 Grafana alert rules, 3 Mimir rules and 70 logged queries since 2025-12-03. Mimir has 19 metrics with 66 active series.

> **Warning:** the first
>
> **Warning:** the second

| Recommendation | Count | Series saved |
| --- | --- | --- |
| Drop metrics that nothing uses | 4 | 16 (24.2%) |
| Remove labels that no query needs | 1 | 6 (9.1%) |
| Remove recording rules whose result nothing uses | 1 | 1 (1.5%) |
| **Together** | | **23 (34.8%)** |

## Drop these metrics

No dashboard, rule, alert or query that was read uses them.

| Metric | Series saved | Note |
| --- | --- | --- |
| `size_bytes` | 6 (9.1%) | only `_bucket`, `_sum`; still in use: `_count` |
| `unused_total` | 6 (9.1%) |  |
| `latency_seconds` | 4 (6.1%) | only `_sum`; still in use: `_bucket`, `_count` |

## Remove these labels

These metrics are in use, but no query needs the labels. Series that differ only in these labels must be
**added up**, which the OpenTelemetry Collector can do. A plain `labeldrop` would lose data.

When one of the series that are added up disappears, for example because a container is gone, the sum falls.
`rate()` takes that for a restart and can show a short peak.

| Metric | Remove | Series | Saved | Labels that are needed | Used by |
| --- | --- | --- | --- | --- | --- |
| `requests_total` | `method` | 12 → 6 | 6 (9.1%) | `code`, `instance` | dashboard “Alerts”, dashboard “Requests \| all” |

## Remove these recording rules

Nothing uses the metrics that they make.

| Rule | Series |
| --- | --- |
| `rule:unused` | 1 (1.5%) |

After that, nothing uses these metrics either, because only those rules read them:

| Metric | Series |
| --- | --- |
| `only_for_rules_total` | 2 (3.0%) |
| `rule:only_for_unused` | 1 (1.5%) |

# For information

These are not recommendations, and are not part of the numbers above.

## Labels to look at yourself

Like the labels above, but these are not known to be counters or histograms. Every query found adds the
series up. For other values, such as temperatures, a sum makes no sense in later queries.

| Metric | Remove | Series | Saved | Labels that are needed | Used by |
| --- | --- | --- | --- | --- | --- |
| `temperature` | `sensor` | 4 → 2 | 2 (3.0%) | `instance` | dashboard “Rooms” |

## Labels that need adding up across targets

No query needs these labels, but they tell scrape targets apart, such as pods. To remove them, one program must see
the series of all targets and add them up. seriesprune can't generate config for that yet.

| Metric | Remove | Series | Saved | Labels that are needed | Used by |
| --- | --- | --- | --- | --- | --- |
| `only_for_rules_total` | `instance` | 2 → 1 | 1 (1.5%) | none | rule “rule:only_for_unused” |
| `used_by_a_used_rule` | `instance` | 2 → 1 | 1 (1.5%) | none | rule “rule:used” |

## Unused, but can't be dropped at scrape time

| Metric | Series | Reason |
| --- | --- | --- |
| `scrape_duration_seconds` | 2 (3.0%) | made for every scrape, after the point where metrics can be dropped |
| `ALERTS` | 1 (1.5%) | made by Mimir for alerting rules |

## Labels that could not be checked

Mimir refused to count the series, probably because there are too many.

| Metric | Series | Reason |
| --- | --- | --- |
| `too_many_total` | 4 (6.1%) | GET /api/v1/query: 422 Unprocessable Entity |

