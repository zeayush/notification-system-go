# syntax=docker/dockerfile:1
# One multi-stage build for every binary: docker build --build-arg CMD=api .

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
# The nested SDK module (A15): go.mod's replace points at it.
COPY pkg/client/go.mod pkg/client/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG CMD
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    test -n "${CMD}" && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/app ./cmd/${CMD}

# No shell in this image: compose healthchecks use `/app healthcheck` (cmd/api).
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
