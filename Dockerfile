# 多阶段构建：前端 → Go 二进制 → 极简运行时
FROM node:20-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci --no-audit --no-fund || npm install --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/web/webdist ./internal/web/webdist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/jarvis ./cmd/jarvis

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata && \
    cp /usr/share/zoneinfo/Asia/Shanghai /etc/localtime 2>/dev/null || true
WORKDIR /app
COPY --from=build /out/jarvis /app/jarvis
COPY config.example.yaml /app/config.example.yaml
ENV JARVIS_ADDR=0.0.0.0:8080 \
    JARVIS_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 8080
CMD ["/app/jarvis"]
