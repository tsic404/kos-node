# The node agent's artifact. An installation renders it into the per-node
# DaemonSet, so the reference built here is what --node-agent-image names.
FROM golang:1.27-alpine AS build

WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -trimpath -ldflags="-s -w" -o /out/kos-node ./cmd/kos-node

FROM alpine:3.22

ARG VERSION=probe-a
ARG REVISION=unknown
LABEL org.opencontainers.image.title="kos-node" \
      org.opencontainers.image.version=$VERSION \
      org.opencontainers.image.revision=$REVISION \
      org.opencontainers.image.source="https://github.com/tsic404/kos-node"

RUN adduser -D -u 65532 -h /home/kos kos
COPY --from=build /out/kos-node /usr/local/bin/kos-node

# The agent reads this host's device tree and authenticates with the mounted
# service account, so it never needs a writable root filesystem.
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/kos-node"]
