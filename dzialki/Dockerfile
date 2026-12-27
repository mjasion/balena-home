# MCP server with land parcel data (EGiB, transaction prices, BDOT10k) and our own findings.
# Reached only through nginx → Cloudflare tunnel → Cloudflare Access (Managed OAuth);
# the server itself has no authentication.
FROM golang:1.27-alpine AS builder

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dzialki .

FROM alpine:3

# The import downloads over HTTPS and never skips certificate checks
RUN apk add --no-cache ca-certificates \
    && adduser -D -u 10001 dzialki \
    && install -d -o dzialki -g dzialki -m 700 /data
COPY --from=builder /build/dzialki /usr/local/bin/dzialki

USER dzialki
VOLUME /data

EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s \
    CMD ["dzialki", "zdrowie"]

ENTRYPOINT ["dzialki"]
CMD ["serve"]
