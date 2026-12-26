# What can be removed from Mimir

2026-01-02. Looked for use in 9 dashboards, 0 Grafana alert rules, 3 Mimir rules and 70 logged queries since 2025-12-03. Mimir has 20 metrics with 70 active series.

> **Warning:** the first
>
> **Warning:** the second

| Recommendation | Count | Series saved |
| --- | --- | --- |
| Drop metrics that nothing uses | 4 | 16 (22.9%) |
| Remove labels that no query needs | 1 | 6 (8.6%) |
| Remove recording rules whose result nothing uses | 1 | 1 (1.4%) |
| **Together** | | **23 (32.9%)** |

## Drop these metrics

No dashboard, rule, alert or query that was read uses them.

| Metric | Series saved | Note |
| --- | --- | --- |
| `size_bytes` | 6 (8.6%) | only `_bucket`, `_sum`; still in use: `_count` |
| `unused_total` | 6 (8.6%) |  |
| `latency_seconds` | 4 (5.7%) | only `_sum`; still in use: `_bucket`, `_count` |

## Remove these labels

These metrics are in use, but no query needs the labels. Series that differ only in these labels must be
**added up**, which the OpenTelemetry Collector can do. A plain `labeldrop` would lose data.

If one of the series that are added up disappears while the others go on, the sum falls. `rate()` takes that for a
restart and shows a peak that never was. This did not happen to these metrics in the last 6 hours.

| Metric | Remove | Series | Saved | Labels that are needed | Used by |
| --- | --- | --- | --- | --- | --- |
| `requests_total` | `method` | 12 → 6 | 6 (8.6%) | `code`, `instance` | dashboard “Alerts”, dashboard “Requests \| all” |

## Remove these recording rules

Nothing uses the metrics that they make.

| Rule | Series |
| --- | --- |
| `rule:unused` | 1 (1.4%) |

After that, nothing uses these metrics either, because only those rules read them:

| Metric | Series |
| --- | --- |
| `only_for_rules_total` | 2 (2.9%) |
| `rule:only_for_unused` | 1 (1.4%) |

# For information

These are not recommendations, and are not part of the numbers above.

## Labels to look at yourself

Every query found adds the series up, but doing that before they are stored may be wrong:

- For values that are not counters, such as temperatures, a sum makes no sense in later queries.
- A sum that falls without a restart makes `rate()` show a peak that never was.

| Metric | Remove | Series | Reason |
| --- | --- | --- | --- |
| `temperature` | `sensor` | 4 → 2 | not known to be a counter or a histogram |
| `unsteady_total` | `container` | 4 → 2 | sums that would have fallen without a restart in the last 6 hours: 1 |

## Labels that need adding up across targets

No query needs these labels, but they tell scrape targets apart, such as pods. To remove them, one program must see
the series of all targets and add them up. seriesprune can't generate config for that yet.

| Metric | Remove | Series | Saved | Labels that are needed | Used by |
| --- | --- | --- | --- | --- | --- |
| `only_for_rules_total` | `instance` | 2 → 1 | 1 (1.4%) | none | rule “rule:only_for_unused” |
| `used_by_a_used_rule` | `instance` | 2 → 1 | 1 (1.4%) | none | rule “rule:used” |

## Unused, but can't be dropped at scrape time

| Metric | Series | Reason |
| --- | --- | --- |
| `scrape_duration_seconds` | 2 (2.9%) | made for every scrape, after the point where metrics can be dropped |
| `ALERTS` | 1 (1.4%) | made by Mimir for alerting rules |

## Labels that could not be checked

Mimir refused to count the series, probably because there are too many.

| Metric | Series | Reason |
| --- | --- | --- |
| `too_many_total` | 4 (5.7%) | GET /api/v1/query: 422 Unprocessable Entity |

