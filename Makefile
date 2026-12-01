# Go runs in Docker (mirrors scripts/go.ps1). Needs the dev DB: container ledge-db on network ledge-net.
GO = docker run --rm --network ledge-net -v "$(CURDIR):/src" -w /src \
	-v ledge-gomod:/go/pkg/mod -v ledge-gocache:/root/.cache/go-build \
	-e DATABASE_URL=postgres://ledge:ledge@ledge-db:5432/ledge?sslmode=disable \
	-e LEDGE_TEST_DATABASE_URL=postgres://ledge:ledge@ledge-db:5432/ledge_test?sslmode=disable \
	golang:1.25 go

# k6 runs against the compose stack (network ledge_default, service app).
K6 = docker run --rm -i --network ledge_default -v "$(CURDIR)/benchmarks/k6:/scripts" \
	-e BASE_URL=http://app:8080 grafana/k6 run

SCRIPT ?= mixed

.PHONY: up down test race bench lint

up:
	docker compose up --build -d

down:
	docker compose down

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

# make bench SCRIPT=transfers   (mixed | burst | deposits_withdrawals | transfers | idempotency_storm)
bench:
	$(K6) /scripts/$(SCRIPT).js

lint:
	$(GO) vet ./...
