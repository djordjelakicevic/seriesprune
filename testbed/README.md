# Testbed

A local, single-node kind cluster with Mimir (monolithic), Loki (single
binary), Grafana and the OpenTelemetry Operator with a Target Allocator.
Public components and synthetic data only.

```sh
sudo make testbed-up # create or converge (re-runnable)
make testbed-smoke   # scraped series reach Mimir?
make testbed-status  # pods + port-forward commands
make testbed-open    # Grafana and Mimir on localhost, until Ctrl+C
make testbed-load    # reload example data, renew the Grafana token
sudo make testbed-stop # pause it, to free memory; testbed-up resumes
sudo make testbed-down # delete everything
```

Scripts use their own kubeconfig (`testbed/.state/kubeconfig`) and never touch
`~/.kube/config`. All versions are pinned in [`versions.env`](versions.env).
