.PHONY: dev-backend dev-frontend build build-all test lint tidy docker-up docker-down eval-dry-run eval-kind

dev-backend:
	go run ./cmd/server

dev-frontend:
	cd web && npm run dev

build:
	go build -o bin/kubeforge-server ./cmd/server
	go build -o bin/kubeforge-mcp ./cmd/mcp
	cd web && npm run build

build-all:
	go build -o bin/kubeforge-server ./cmd/server
	go build -o bin/kubeforge-mcp ./cmd/mcp
	go build -o bin/kubeforge-eval ./cmd/eval
	cd web && npm run build

test:
	go test -v -race ./...

lint:
	golangci-lint run ./...

tidy:
	go mod tidy

docker-up:
	docker compose -f deploy/docker/docker-compose.yaml up -d

docker-down:
	docker compose -f deploy/docker/docker-compose.yaml down

eval-dry-run:
	go run ./cmd/eval --dry-run

eval-kind:
	go run ./cmd/eval --context "$(EVAL_CONTEXT)" --kubeconfig "$(EVAL_KUBECONFIG)" --repeat 3 --output-md bin/eval-report.md --output-json bin/eval-report.json
