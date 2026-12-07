// This directory is NOT a real module. The *_test.go files here are compiled
// into the kafkalet root package (package main) via `go test -overlay` by
// e2e/scripts/run-backend-tests.sh, so they can call the Wails-bound App methods
// directly. This go.mod only exists to keep `go test ./...` / `go vet ./...` at
// the repo root from trying to build these files on their own.
module kafkalet-e2e-backend-overlay

go 1.25.0
