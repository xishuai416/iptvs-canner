FROM golang:1.20-alpine AS builder
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/iptvs-canner .

FROM alpine:3.19
RUN apk add --no-cache git ca-certificates tzdata ffmpeg
COPY --from=builder /out/iptvs-canner /usr/local/bin/iptvs-canner
WORKDIR /app
VOLUME ["/app/config", "/app/output", "/app/state", "/app/.cache"]
ENTRYPOINT ["/usr/local/bin/iptvs-canner"]
CMD ["-config", "config", "-out", "output", "-state", "state", "-cache", ".cache/repos", "-probe", "-interval", "6"]
