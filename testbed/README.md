# Testbed

A local, single-node kind cluster with Mimir (monolithic), Loki (single
binary), Grafana and the OpenTelemetry Operator with a Target Allocator.
Public components and synthetic data only.

> Status: work in progress, not yet verified end to end.

```sh
make testbed-up      # create or converge (re-runnable)
make testbed-smoke   # scraped series reach Mimir?
make testbed-status  # pods + port-forward commands
make testbed-down    # delete everything
```

Scripts use their own kubeconfig (`testbed/.state/kubeconfig`) and never touch
`~/.kube/config`. All versions are pinned in [`versions.env`](versions.env).
