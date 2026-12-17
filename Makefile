# Mosavi Moments - Makefile

BINARY_NAME=mosavi-moments
MAIN_PATH=./main.go
BUILD_DIR=./bin
GOLANGCI_VERSION=v2.1.6

.DEFAULT_GOAL := help

help: ## Show this help
	@echo "Mosavi Moments - available make targets:"
	@echo ""
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2}'
	@echo ""

install-tools: ## Install golangci-lint
	@curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/HEAD/install.sh | sh -s -- -b $$(go env GOPATH)/bin $(GOLANGCI_VERSION)

lint: ## Run golangci-lint
	@golangci-lint run ./...

lint-fix: ## Run golangci-lint with auto-fix
	@golangci-lint run --fix ./...

format: ## Format code
	@gofmt -s -w .

test: ## Run all tests
	@go test -v ./...

test-cover: ## Run tests and generate a coverage report
	@go test -v -coverprofile=coverage.out ./...
	@go tool cover -html=coverage.out -o coverage.html

test-race: ## Run tests with the race detector
	@go test -race ./...

build: ## Build the binary into ./bin
	@mkdir -p $(BUILD_DIR)
	@CGO_ENABLED=0 go build -ldflags="-w -s" -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_PATH)

run: ## Run the service
	@go run $(MAIN_PATH)

mod-tidy: ## Tidy dependencies
	@go mod tidy

clean: ## Remove build artifacts
	@rm -rf $(BUILD_DIR)
	@rm -f coverage.out coverage.html

.PHONY: help install-tools lint lint-fix format test test-cover test-race build run mod-tidy clean
