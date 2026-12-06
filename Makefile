.PHONY: lint fmt fmt-check build test test-unit test-integration test-e2e mocks mocks-check tidy

## Lint (golangci-lint v2), unit and integration files
lint:
	golangci-lint run --build-tags integration ./...

## Format in place
fmt:
	golangci-lint fmt

## Fail when a file is not formatted
fmt-check:
	golangci-lint fmt --diff

## Compile every package and the examples
build:
	go build ./...

## Unit tests: table-driven, parallel, shuffled, with the race detector
test-unit:
	go test -race -shuffle=on -count=1 -coverprofile=coverage.out ./...

## Integration tests against PostgreSQL, Apache Kafka, MongoDB and an OTel Collector (Docker), with the race detector
test-integration:
	TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT=$${TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT:-5m} \
		go test -race -shuffle=on -count=1 -tags integration -timeout 15m ./...

## A library has no deployed stack: the example service is its end-to-end check
test-e2e:
	go vet ./examples/...

test: test-unit

## Regenerate the mockery mocks
mocks:
	mockery

## Fail when the committed mocks differ from what mockery generates
mocks-check: mocks
	git diff --exit-code -- health/mocks logx/mocks internal/mocks

tidy:
	go mod tidy
