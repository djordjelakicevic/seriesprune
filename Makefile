# seriesprune — developer entry points. Run `make help` for the list.
#
# Tool versions are pinned here so local runs and CI agree.
GOLANGCI_LINT_VERSION := v2.15.0
GO_LICENSES_VERSION   := v2.0.1
GORELEASER_VERSION    := v2.20.3
GOVULNCHECK_VERSION   := v1.10.0

# Licences allowed for dependencies.
ALLOWED_LICENSES := Apache-2.0,MIT,BSD-2-Clause,BSD-3-Clause

BIN := bin/seriesprune

# The OpenTelemetry Collector that the generated config is tested with: the
# same version as in the testbed.
OTELCOL_VERSION := $(shell sed -n 's/^OTEL_COLLECTOR_IMAGE=.*:\(.*\)"$$/\1/p' testbed/versions.env)
OTELCOL := bin/otelcol-contrib-$(OTELCOL_VERSION)
OTELCOL_URL := https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v$(OTELCOL_VERSION)
PKG := ./...

.DEFAULT_GOAL := help
.PHONY: help build test test-collector lint fmt tidy licenses vuln release-check clean testbed-up testbed-down testbed-status testbed-smoke testbed-open testbed-load testbed-stop

help: ## Show this help
	@awk 'BEGIN{FS=":.*## "} /^[a-zA-Z_-]+:.*## /{printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build the binary into bin/
	go build -trimpath -o $(BIN) ./cmd/seriesprune

test: ## Run unit tests with the race detector
	go test -race -count=1 $(PKG)

test-collector: $(OTELCOL) ## Test the generated config with a real OpenTelemetry Collector (downloads it once, 100 MB)
	OTELCOL=$(CURDIR)/$(OTELCOL) go test -count=1 -run Collector ./internal/generate/otel

# Downloads into a folder of its own, and only keeps the program if its checksum
# is the one that the project published.
$(OTELCOL):
	@mkdir -p $@.tmp
	cd $@.tmp && file=otelcol-contrib_$(OTELCOL_VERSION)_$$(go env GOOS)_$$(go env GOARCH).tar.gz && \
	  curl -sSfLO $(OTELCOL_URL)/$$file -O $(OTELCOL_URL)/$$file.sha256 && \
	  echo "$$(cut -d' ' -f1 $$file.sha256)  $$file" | sha256sum -c - && \
	  tar -xzf $$file otelcol-contrib
	mv $@.tmp/otelcol-contrib $@ && rm -r $@.tmp

lint: ## Run golangci-lint (formatters + linters)
	golangci-lint run $(PKG)

fmt: ## Format code in place
	golangci-lint fmt $(PKG)

tidy: ## Tidy go.mod/go.sum and fail if they changed (CI uses this)
	go mod tidy
	git diff --exit-code -- go.mod go.sum

licenses: ## Fail if any dependency has a licence outside the allow-list
	go run github.com/google/go-licenses/v2@$(GO_LICENSES_VERSION) check $(PKG) --allowed_licenses=$(ALLOWED_LICENSES)

vuln: ## Scan dependencies and stdlib for known vulnerabilities (govulncheck)
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) $(PKG)

release-check: ## Validate .goreleaser.yaml and do a local snapshot build (no publish, no signing)
	goreleaser check
	goreleaser release --snapshot --clean --skip=sign,sbom,publish

clean: ## Remove build output
	rm -rf bin dist

testbed-up: ## Create the kind testbed (Mimir, Loki, Grafana, OTel Operator)
	./testbed/up.sh

testbed-stop: ## Stop the testbed to free memory; testbed-up starts it again
	docker stop seriesprune-testbed-control-plane

testbed-down: ## Delete the kind testbed
	./testbed/down.sh

testbed-status: ## Show testbed pods and how to reach the UIs
	./testbed/status.sh

testbed-open: ## Make Grafana and Mimir reachable on localhost until Ctrl+C
	./testbed/open.sh

testbed-load: ## Reload the example dashboards and rules, and renew the Grafana token
	./testbed/load.sh

testbed-smoke: ## End-to-end check: scraped series reach Mimir
	./testbed/smoke.sh
