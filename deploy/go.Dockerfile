FROM node:24-bookworm AS web
WORKDIR /build/web
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27.4-bookworm AS go-build
WORKDIR /build/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -trimpath -o /out/api ./cmd/api && \
    CGO_ENABLED=0 go build -trimpath -o /out/worker ./cmd/worker

FROM debian:bookworm-slim
ARG REVISION
LABEL org.opencontainers.image.revision=${REVISION}
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl ffmpeg && \
    rm -rf /var/lib/apt/lists/* && install -d -o 10001 -g 10001 /var/lib/video/assets
WORKDIR /app
COPY --from=go-build /out/ /usr/local/bin/
COPY --from=web /build/web/dist/ /app/web/dist/
COPY web/index.html web/styles.css web/coast.webp /app/web/
USER 10001:10001
CMD ["api", "-web-dir", "/app/web"]
