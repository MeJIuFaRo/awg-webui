FROM ubuntu:24.04@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b

ARG WARP_VERSION=2026.9.3927.0
RUN set -eu; export DEBIAN_FRONTEND=noninteractive; \
    test "$(dpkg --print-architecture)" = amd64; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl gnupg iproute2 iptables nftables python3 wireguard-tools; \
    curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 https://pkg.cloudflareclient.com/pubkey.gpg -o /tmp/warp-repository.asc; \
    actual=$(gpg --batch --show-keys --with-colons /tmp/warp-repository.asc | awk -F: '$1=="pub"{primary=1} $1=="fpr" && primary{print $10; primary=0}'); \
    test "$actual" = C068A2B5771775193CBE1F2F6E2DD2174FA1C3BA; \
    gpg --batch --dearmor -o /usr/share/keyrings/cloudflare-warp.gpg /tmp/warp-repository.asc; \
    echo 'deb [arch=amd64 signed-by=/usr/share/keyrings/cloudflare-warp.gpg] https://pkg.cloudflareclient.com/ noble main' > /etc/apt/sources.list.d/cloudflare-warp.list; \
    apt-get update; \
    apt-get install -y --no-install-recommends "cloudflare-warp=$WARP_VERSION"; \
    rm -f /tmp/warp-repository.asc; rm -rf /var/lib/apt/lists/*; \
    install -d -m 0755 /run/cloudflare-warp /var/log/cloudflare-warp; \
    install -d -m 0700 /var/lib/cloudflare-warp /var/lib/awg-warp /run/gateway

RUN set -eu; \
    curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 \
      https://github.com/ViRb3/wgcf/releases/download/v2.3.1/wgcf_2.3.1_linux_amd64 -o /tmp/wgcf; \
    echo '4fb7a136aa470ece11d17949c7db07b040ec9c604742dc8680bcf1889f85d0c8  /tmp/wgcf' | sha256sum -c -; \
    install -m 0755 /tmp/wgcf /usr/local/bin/wgcf; rm -f /tmp/wgcf

COPY gateway.py /opt/awg-warp/gateway.py
ENTRYPOINT ["python3", "-I", "-B", "/opt/awg-warp/gateway.py"]
