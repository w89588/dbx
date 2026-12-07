# syntax=docker/dockerfile:1
FROM golang:1.24.13-bookworm AS builder
WORKDIR /build
COPY go.mod go.sum *.go index.html app.js ./
RUN go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/dbx-team .
RUN install -d -m 0700 -o 65532 -g 65532 /out/team-data && touch /out/team-data/.keep && chown 65532:65532 /out/team-data/.keep

FROM scratch
COPY --from=builder /out/dbx-team /dbx-team
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder --chown=65532:65532 /out/team-data /team-data
USER 65532:65532
EXPOSE 4224
ENTRYPOINT ["/dbx-team"]
