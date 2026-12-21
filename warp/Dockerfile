FROM ubuntu:24.04@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b

RUN set -eu; export DEBIAN_FRONTEND=noninteractive; \
    test "$(dpkg --print-architecture)" = amd64; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl iproute2 iptables nftables python3 wireguard-tools \
      libdbus-1-3 libnss3-tools libcap2-bin libpcap0.8t64 libtss2-esys-3.0.2-0t64 libtss2-tctildr0t64; \
    rm -rf /var/lib/apt/lists/*; \
    install -d -m 0755 /run/cloudflare-warp /var/log/cloudflare-warp; \
    install -d -m 0700 /var/lib/cloudflare-warp /var/lib/awg-warp

RUN set -eu; \
    curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 \
      https://github.com/ViRb3/wgcf/releases/download/v2.3.1/wgcf_2.3.1_linux_amd64 -o /tmp/wgcf; \
    echo '4fb7a136aa470ece11d17949c7db07b040ec9c604742dc8680bcf1889f85d0c8  /tmp/wgcf' | sha256sum -c -; \
    install -m 0755 /tmp/wgcf /usr/local/bin/wgcf; rm -f /tmp/wgcf

COPY LICENSE docs/THIRD_PARTY_NOTICES.md /usr/share/doc/awg-webui/
COPY licenses/wgcf.txt /usr/share/doc/awg-webui/licenses/
# Keep the paths used by wgcf and the Cloudflare daemon, including its registration.
RUN install -d -m 0700 /vol/warp_data/wgcf-state /vol/warp_data/masque-account /vol/warp_data/masque-cache /vol/warp_data/warp-control \
    && rmdir /var/lib/awg-warp /var/lib/cloudflare-warp \
    && ln -s /vol/warp_data/wgcf-state /var/lib/awg-warp \
    && ln -s /vol/warp_data/masque-account /var/lib/cloudflare-warp \
    && ln -s /vol/warp_data/masque-cache /var/cache/awg-warp
COPY warp/gateway.py /opt/awg-warp/gateway.py
ENTRYPOINT ["python3", "-I", "-B", "/opt/awg-warp/gateway.py"]
