# iofog-nats – NATS server wrapper for Eclipse ioFog

BINARY      := iofog-nats
CMD_PATH    := ./cmd/iofog-nats
BINARY_PATH := bin/$(BINARY)
LDFLAGS     := -trimpath -ldflags="-s -w"
IMAGE       ?= iofog-nats:latest

GOBIN ?= $(shell go env GOBIN)
ifeq ($(GOBIN),)
GOBIN := $(shell go env GOPATH)/bin
endif

export PATH := $(GOBIN):$(PATH)

# golangci-lint — pinned version; override with GOLANGCI_LINT_VERSION=vX.Y.Z
GOLANGCI_LINT_VERSION ?= v2.16.0
GOLANGCI_LINT         := $(GOBIN)/golangci-lint

GOVULNCHECK_VERSION ?= v1.11.0
GOSEC_VERSION ?= v2.30.0
GOSEC_SCOPE           := ./cmd/... ./internal/...

# license-gen writes the SBOM files from sbom.json
LICENSEGEN_VERSION ?= v1.0.0
LICENSEGEN         := go run github.com/Datasance/license-gen/cmd/license-gen@$(LICENSEGEN_VERSION)

.PHONY: all build test lint lint-fix install-lint fmt fmt-check vet vulncheck security-code sbom sbom-check clean install docker-build

all: build test

build:
	@mkdir -p bin
	go build $(LDFLAGS) -o $(BINARY_PATH) $(CMD_PATH)

test:
	go test ./...

.PHONY: $(GOLANGCI_LINT)
$(GOLANGCI_LINT):
	@if [ "$$($(GOLANGCI_LINT) version --short 2>/dev/null)" != "$(GOLANGCI_LINT_VERSION:v%=%)" ]; then \
		echo "Installing golangci-lint $(GOLANGCI_LINT_VERSION) -> $(GOBIN)..."; \
		curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/master/install.sh \
			| sh -s -- -b $(GOBIN) $(GOLANGCI_LINT_VERSION); \
	fi

install-lint: $(GOLANGCI_LINT)
	@$(GOLANGCI_LINT) version

lint: $(GOLANGCI_LINT) fmt-check
	@echo "Running golangci-lint $(GOLANGCI_LINT_VERSION)..."
	@$(GOLANGCI_LINT) run --config .golangci.yaml

lint-fix: $(GOLANGCI_LINT)
	@echo "Running golangci-lint $(GOLANGCI_LINT_VERSION) with --fix..."
	@$(GOLANGCI_LINT) run --config .golangci.yaml --fix

fmt:
	go fmt ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || (echo "Run 'make fmt' or 'gofmt -w .'"; exit 1)

vet:
	go vet ./...

vulncheck:
	@echo "Running govulncheck..."
	@echo "Installing govulncheck $(GOVULNCHECK_VERSION) with $$(go env GOVERSION)..."
	@go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	@chmod +x scripts/vulncheck.sh
	@scripts/vulncheck.sh
	@echo "Verifying module integrity..."
	@go mod verify

security-code:
	@echo "Running Go static security analysis..."
	@echo "Installing gosec $(GOSEC_VERSION) with $$(go env GOVERSION)..."
	@go install github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)
	@gosec -exclude-dir=build $(GOSEC_SCOPE)

sbom:
	$(LICENSEGEN)

sbom-check:
	$(LICENSEGEN) -check

clean:
	rm -rf bin/

install: build
	go install $(LDFLAGS) $(CMD_PATH)

docker-build:
	docker build -t $(IMAGE) .
