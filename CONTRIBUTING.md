# Contributing to AGCI

Thank you for contributing to AGCI (Anti-Gravity Context Inspector).

## Development Requirements

- Go 1.24+ (tested on Go 1.27.5 on Ubuntu/WSL)
- Local-first, read-only design: never modify source Antigravity transcripts or add network/telemetry dependencies.
- Never commit private transcripts, credentials, or unapproved raw evidence fixtures.

## Workflow

```bash
go fmt ./...
go vet ./...
go test -race -cover ./...
go test -bench=. -benchmem ./...
```

All pull requests must pass formatting, `go vet`, `-race` tests, and cross-platform build checks.
