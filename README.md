# seriesprune

> Working name. Pre-alpha: only single PromQL queries can be analyzed so far.

A **read-only** analyzer for self-hosted Grafana Mimir and Prometheus. It works
out which metrics and labels nobody uses (from Grafana dashboards, ruler rules,
query logs and cardinality) and generates config that removes them safely:
OTel Collector processors and Prometheus Operator `metricRelabelings`,
delivered as a Git pull request.

It never writes to Grafana, Mimir or Loki.

## Try it

```sh
make build
./bin/seriesprune analyze --query 'sum by (job) (rate(http_requests_total{code="500"}[5m]))'
```

```
METRIC               LABELS USED
http_requests_total  code, job
```

## Quick start (development)

Requires Go 1.27, golangci-lint v2, Docker, kind, kubectl and helm.

```sh
make help          # list targets
make lint test     # what CI runs
make build         # -> bin/seriesprune
make testbed-up    # local kind cluster: Mimir, Loki, Grafana, OTel Operator
make testbed-down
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
