.PHONY: dev-backend dev-frontend build test lint docker-up docker-down tidy

dev-backend:
	go run ./cmd/server

dev-frontend:
	cd web && npm run dev

build:
	go build -o bin/kubeforge-server ./cmd/server
	go build -o bin/kubeforge-mcp ./cmd/mcp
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
