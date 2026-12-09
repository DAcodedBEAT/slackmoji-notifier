.PHONY: check lint vet test coverage build goreleaser-check secrets install-golangci-lint

# Full local check; matches CI.
check: lint vet test goreleaser-check

lint: install-golangci-lint
	golangci-lint run

vet:
	go vet ./...

test:
	go test ./... -shuffle on -race -coverprofile=coverage.out

coverage: test
	go tool cover -html=coverage.out

build:
	go run github.com/goreleaser/goreleaser/v2@v2.17.0 build --single-target --snapshot --clean

goreleaser-check:
	go run github.com/goreleaser/goreleaser/v2@v2.17.0 check

# Requires gitleaks: https://github.com/gitleaks/gitleaks
secrets:
	gitleaks detect --source . --no-banner

install-golangci-lint:
	@command -v golangci-lint >/dev/null 2>&1 || { \
		echo "Installing golangci-lint..."; \
		curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/master/install.sh | sh -s -- -b $$(go env GOPATH)/bin; \
	}
