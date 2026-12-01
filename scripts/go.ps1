# Run any go subcommand inside golang:1.25 (Go is not installed on the host).
# Usage: ./scripts/go.ps1 test -race ./...
$root = (Resolve-Path "$PSScriptRoot\..").Path
docker run --rm --network ledge-net `
    -v "${root}:/src" -w /src `
    -v ledge-gomod:/go/pkg/mod -v ledge-gocache:/root/.cache/go-build `
    -e "DATABASE_URL=postgres://ledge:ledge@ledge-db:5432/ledge?sslmode=disable" `
    -e "LEDGE_TEST_DATABASE_URL=postgres://ledge:ledge@ledge-db:5432/ledge_test?sslmode=disable" `
    golang:1.25 go @args
exit $LASTEXITCODE
