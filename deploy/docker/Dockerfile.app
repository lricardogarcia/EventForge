# syntax=docker/dockerfile:1
# Builds both Go binaries: the EventForge server and the demo receiver.
FROM golang:1.27.5-alpine3.25 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
COPY demo ./demo
ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/eventforge ./cmd/eventforge && \
    go build -trimpath -ldflags="-s -w" -o /out/receiver ./demo/receiver

FROM scratch AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
USER 65532:65532

# Test-only webhook sink. Never deploy it to production.
FROM runtime AS receiver
COPY --from=build /out/receiver /receiver
EXPOSE 8090
ENTRYPOINT ["/receiver"]

FROM runtime AS app
COPY --from=build /out/eventforge /eventforge
EXPOSE 4811 8081
ENTRYPOINT ["/eventforge"]
