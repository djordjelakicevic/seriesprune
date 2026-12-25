# Test data

`kube-prometheus-queries.json` holds the unique PromQL expressions from the
dashboards and rules in
[kube-prometheus](https://github.com/prometheus-operator/kube-prometheus)
v0.19.0 (`manifests/grafana-dashboardDefinitions.yaml` and
`manifests/*prometheusRule.yaml`), licensed under Apache-2.0. The queries are
unchanged; only the surrounding JSON and YAML was removed.

`kube-prometheus-usage.golden` is what this package reports for them. After an
intended change, update it and review the diff:

    go test ./internal/promql -update
