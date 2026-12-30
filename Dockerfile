# syntax=docker/dockerfile:1

# --- build -------------------------------------------------------------------
# cgo is required: the core must be built with CGO_ENABLED=1 to load Go plugins,
# and the plugin has to be built by the same toolchain as the core.
FROM golang:1.27-bookworm AS build

WORKDIR /src

ARG VERSION=0.1.0

COPY go.mod ./
COPY pkg ./pkg
COPY internal ./internal
COPY cmd ./cmd

ENV CGO_ENABLED=1 GOOS=linux

# No -trimpath here: the hash of every shared package must match between the
# core and a plugin, and -trimpath rewrites file paths, which changes it.
RUN go build -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/homelab-monitor ./cmd/homelab-monitor

# reference plugin, built against the same core with the same flags
COPY examples ./examples
RUN cd examples/echo-module && \
    CGO_ENABLED=1 go build -buildmode=plugin -o /out/echo.so .

# --- runtime -----------------------------------------------------------------
FROM debian:bookworm-slim

RUN useradd --system --uid 10001 --home-dir /opt/homelab-monitor \
      --shell /usr/sbin/nologin homelab \
 && install -d -o homelab -g homelab /opt/homelab-monitor/plugins /etc/homelab-monitor

COPY --from=build /out/homelab-monitor /usr/local/bin/homelab-monitor
COPY --from=build /out/echo.so /opt/homelab-monitor/plugins/echo.so
COPY --chown=homelab:homelab deploy/config.docker.json /etc/homelab-monitor/config.json

USER homelab
WORKDIR /opt/homelab-monitor

EXPOSE 7777

ENTRYPOINT ["/usr/local/bin/homelab-monitor"]
CMD ["-config", "/etc/homelab-monitor/config.json"]
