FROM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS compiler
ENV GOMAXPROCS=1 GOMEMLIMIT=430MiB
WORKDIR /src
FROM compiler AS app-build
RUN apk add --no-cache build-base
COPY app/go.mod app/go.sum ./
RUN go mod download && go mod verify
COPY app/*.go app/relay_remote.sh ./
COPY app/loglevel/*.go ./loglevel/
COPY app/portbind/*.go ./portbind/
COPY app/paneladdr/*.go ./paneladdr/
RUN --mount=type=cache,target=/root/.cache/go-build go build -mod=readonly -trimpath -ldflags="-s -w -linkmode external -extldflags -static" -o /app .

FROM compiler AS dns-build
COPY dns/go.mod dns/go.sum ./
RUN go mod download && go mod verify
COPY dns/*.go ./
RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" -o /dnsd .

FROM compiler AS edge-build
COPY app/go.mod ./
COPY app/loglevel/*.go ./loglevel/
COPY app/paneladdr/*.go ./paneladdr/
COPY app/edge/*.go ./edge/
RUN --network=none --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /awg-edge ./edge

FROM caddy:2.11.9-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0 AS caddy-bin

FROM compiler AS udp-build
# Keep the same AmneziaWG version as the agent base and the release source bundle.
ADD --checksum=sha256:5390f79949b9972669d006de95778ea9883fc16f7712a8b9ebfe63f96b52cf57 https://codeload.github.com/amnezia-vpn/amneziawg-go/tar.gz/refs/tags/v3.1.20261116 /tmp/awg.tar.gz
RUN tar -xzf /tmp/awg.tar.gz --strip-components=1 && CGO_ENABLED=0 go list -mod=readonly -deps . >/dev/null && go mod verify
COPY app/portbind/client.go ./conn/portbind/
COPY deploy/host_port_linux.go ./conn/
COPY app/loglevel/*.go ./loglevel/
COPY app/awg_log.go deploy/awg_log_linux.go ./
# Select the listener once per IPv4/IPv6 pair. Fail if the pinned source changes.
RUN --network=none --mount=type=cache,target=/root/.cache/go-build \
    test "$(grep -c '^again:$' conn/bind_std.go)" = 1 && \
    test "$(grep -c 'logger := device.NewLogger(' main.go)" = 1 && \
    sed -i 's/logger := device.NewLogger(/logger := newAWGLogger(/' main.go && \
    sed -i '/^again:$/a\    listenNet := hostListeners(uport)' conn/bind_std.go && \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" -o /amneziawg-go .

FROM amneziavpn/amneziawg-go:3.1.20261116@sha256:e6ac67745f024e3e41a4897b8e72f090cd15c375e42c7e3e6f9c981e057edafd AS agent
# Populate the writer's volume at create time. Readers use nocopy subpaths.
# The control aliases also let an existing 12-volume installation use its old mounts.
RUN set -eu; \
    mkdir -p /vol/awg_data /vol/awg_control; \
    cd /vol/awg_data; \
    mkdir identity state dnsdata agentrun dnsrun proxy metrics; \
    chown 10002:10002 dnsdata dnsrun; chmod 0700 identity state dnsdata; \
    chown 0:10001 agentrun metrics; chmod 0750 agentrun dnsrun metrics; \
    for sub in agentrun dnsrun proxy; do ln -s "/vol/awg_data/$sub" "/vol/awg_control/$sub"; done \
    && ln -s /vol/awg_data/identity /secret && ln -s /vol/awg_data/state /state \
    && ln -s /vol/awg_data/dnsdata /dnsdata && ln -s /vol/awg_control/proxy /proxy
COPY --from=udp-build /amneziawg-go /usr/bin/amneziawg-go
COPY --from=dns-build /dnsd /dnsd
COPY licenses/ /usr/share/doc/awg-webui/licenses/
COPY LICENSE docs/THIRD_PARTY_NOTICES.md /usr/share/doc/awg-webui/
COPY --from=app-build /app /app
# AmneziaVPN transfers files with docker cp. On a read-only rootfs Docker
# can write to a mounted volume but not directly to a tmpfs destination.
RUN mkdir -p /opt /vol/awg_data/native/amnezia/awg /vol/awg_data/native/tmp \
    && chmod 0700 /vol/awg_data/native /vol/awg_data/native/amnezia /vol/awg_data/native/amnezia/awg /vol/awg_data/native/tmp \
    && ln -s /vol/awg_data/native/amnezia /opt/amnezia \
    && mv /tmp /tmp.base && ln -s /vol/awg_data/native/tmp /tmp
COPY --chmod=0755 deploy/native-awg.sh /usr/local/bin/awg
# /run is tmpfs. Set up aliases after mounting it and keep legacy socket mounts intact.
ENTRYPOINT ["/bin/sh", "-ec", "test -d /run/agent || ln -s /vol/awg_control/agentrun /run/agent; test -d /run/dns || ln -s /vol/awg_control/dnsrun /run/dns; test -d /run/metrics || ln -s /vol/awg_data/metrics /run/metrics; exec /app agent"]

FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS web
COPY --from=caddy-bin /usr/bin/caddy /usr/bin/caddy
COPY --from=edge-build /awg-edge /usr/local/bin/awg-edge
RUN mkdir -p /vol/web_data/certificates /vol/web_data/caddy_config /run/awg-tls \
    && mkdir -p /vol/awg_control/agentrun /vol/awg_control/dnsrun /vol/awg_control/proxy \
    && ln -s /vol/web_data/certificates /data && ln -s /vol/web_data/caddy_config /config \
    && ln -s /vol/awg_control/proxy /proxy && ln -s /vol/awg_control/agentrun /run/agent \
    && ln -s /vol/awg_control/dnsrun /run/dns
# This image serves both web and events. Leave legacy mount points absent:
# mounting over symlinks can hide them underneath a later parent mount.
RUN mkdir -p /vol/events_data/logging /vol/events_control \
    && chown 10001:10001 /vol/events_data/logging && chmod 0755 /vol/events_data/logging
RUN for dir in /vol/web_data/auth /vol/web_data/auth-key /vol/web_data/restore \
        /vol/events_data/traffic /vol/events_data/events /vol/events_data/eventrun \
        /vol/events_data/panel_addresses /vol/events_data/port-run; do \
      mkdir -p "$dir" && chown 10001:10001 "$dir" && chmod 0700 "$dir" || exit 1; \
    done \
    && ln -s /vol/events_data/eventrun /vol/events_control/eventrun \
    && ln -s /vol/events_data/panel_addresses /vol/events_control/panel_addresses \
    && ln -s /vol/web_data/auth /auth && ln -s /vol/web_data/auth-key /auth-key \
    && ln -s /vol/events_data/traffic /traffic && ln -s /vol/events_data/events /events \
    && ln -s /vol/events_control/eventrun /run/events && ln -s /vol/events_control/panel_addresses /panel
COPY licenses/ /usr/share/doc/awg-webui/licenses/
COPY LICENSE docs/THIRD_PARTY_NOTICES.md /usr/share/doc/awg-webui/
COPY --from=app-build /app /app
COPY --chown=10001:10001 web /web
# Hash the sorted manifest of file digests and relative paths, independent of the release.
RUN --network=none set -eo pipefail; cd /web; export LC_ALL=C; \
    find . -type f ! -path ./ui-build ! -path ./release-version -print0 | \
    sort -z | xargs -0 sha256sum | sha256sum | cut -d ' ' -f1 > ui-build; \
    grep -Eq '^[0-9a-f]{64}$' ui-build
# Embed only the GitHub version. Docker tags and the VPN protocol version can differ.
RUN --network=none --mount=type=bind,source=deploy/release.json,target=/tmp/release.json \
    sed -n 's/^ *"version": *"\(v[0-9][0-9.]*\)".*/\1/p' /tmp/release.json > /web/release-version && \
    test "$(wc -l < /web/release-version)" -eq 1 && grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' /web/release-version
USER 10001:10001
RUN test -s /web/index.html && test -s /web/app.js && find /web -type f -exec cat {} + >/dev/null
ENTRYPOINT ["/app"]
CMD ["web"]
