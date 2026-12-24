BIN := bin/otel-privacy-proxy

# Options for the program, for example: make install ARGS="--port 443"
ARGS ?=

.DEFAULT_GOAL := help
.PHONY: help build check fmt lint test cert trust untrust serve install uninstall status restart logs debug capture

help: ## Show this help
	@awk -F ':.*## ' '/^[a-z]+:.*## / { printf "  make %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Build the program into bin/
	go build -o bin/ ./cmd/otel-privacy-proxy

check: lint test build ## Run every check

fmt: ## Format the code
	golangci-lint fmt

lint: ## Check go.mod, code and formatting
	go mod tidy -diff
	golangci-lint run

test: ## Run the tests
	go test -race ./...

cert: ## Issue a local certificate: make cert DOMAIN=otel.example.test
	@./generate-certs.sh $(DOMAIN)

trust: build ## Trust the local CA in macOS browsers. DOMAIN is needed only with several certificates
	@$(BIN) trust $(if $(DOMAIN),--domain $(DOMAIN))

untrust: build ## Remove the local CA from the login keychain
	@$(BIN) untrust $(if $(DOMAIN),--domain $(DOMAIN))

serve: build ## Run the proxy in this terminal
	@$(BIN) serve $(ARGS)

install: build ## Build and register the macOS service
	@$(BIN) install $(ARGS)

uninstall status restart logs debug capture: $(BIN)
	@$(BIN) $@ $(ARGS)

uninstall: ## Remove the macOS service
status: ## Show the service status
restart: ## Restart the service, for example after make build
logs: ## Show recent service logs, or follow them with ARGS=-f
debug: ## Show masked requests live
capture: ## Capture masked samples for tests

# Builds only if the program is missing, so that these commands never replace a running service.
$(BIN):
	@$(MAKE) build
