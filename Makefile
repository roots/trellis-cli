# trellis embeds the linux trellis-agent it uploads to servers; build the
# agents before building trellis.

.PHONY: build
build: agents
	go build -o trellis ./cmd/trellis

# The linux agents (amd64, arm64), gzipped into internal/agentbin/files.
.PHONY: agents
agents:
	go generate ./internal/agentbin

.PHONY: test
test:
	@test -z "$$(gofmt -l internal cmd)" || { gofmt -l internal cmd; exit 1; }
	go vet ./...
	go test ./...
