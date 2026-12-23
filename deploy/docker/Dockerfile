# Stage 1: Build Frontend
FROM node:24-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci || npm install
COPY web/ ./
RUN npm run build

# Stage 2: Build Go Backend
FROM golang:1.26-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/kubeforge-server ./cmd/server

# Stage 3: Runtime (includes Go toolchain so local sandbox_run_go_check works inside the container)
FROM golang:1.26-alpine
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S kubeforge \
    && adduser -S -G kubeforge kubeforge
WORKDIR /app
COPY --from=go-builder /out/kubeforge-server /app/kubeforge-server
COPY --from=web-builder /src/web/dist /app/web/dist
COPY config.yaml /app/config.yaml
RUN mkdir -p /app/data /app/workspace \
    && chown -R kubeforge:kubeforge /app
USER kubeforge
EXPOSE 8080
ENTRYPOINT ["/app/kubeforge-server"]
