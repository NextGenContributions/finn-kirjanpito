FROM golang:1.27-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION
RUN mkdir -p /out/data && chown 65532:65532 /out/data
RUN ver="${VERSION:-$(tr -d '[:space:]' < VERSION)}" && \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${ver}" -o /out/finn-kirjanpito ./cmd/finn-kirjanpito

FROM gcr.io/distroless/static-debian12:nonroot

WORKDIR /app

COPY --from=builder /out/finn-kirjanpito /finn-kirjanpito
COPY --from=builder --chown=65532:65532 /out/data /data

ENV DATA_DIR=/data
ENV PORT=8080

VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/finn-kirjanpito", "healthcheck"]

ENTRYPOINT ["/finn-kirjanpito"]
