# One image with every Trellis program and the templates.
# compose.yaml says which program each service runs.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/... && chmod -R a+rX templates

FROM alpine:3.22
RUN adduser -D -u 10001 trellis
COPY --from=build /out/ /usr/local/bin/
WORKDIR /trellis
COPY --from=build /src/templates templates
USER trellis
