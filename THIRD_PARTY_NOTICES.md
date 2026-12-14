# Third-party notices and corresponding source

AWG WebUI is distributed under GPL-3.0-only. Third-party components retain their own notices and terms. This is an independent project. Amnezia, AdGuard and the other upstream projects do not endorse this distribution.

* The configuration and connection export formats follow [AmneziaVPN 5.1.1.10](https://github.com/amnezia-vpn/amnezia-client/tree/5.1.1.10/client), GPLv3. No administrative SSH credentials are part of exported profiles.
* The agent image uses [amneziawg-go v3.1.20261116](https://github.com/amnezia-vpn/amneziawg-go/tree/v3.1.20261116) and [amneziawg-tools v3.1.20260812](https://github.com/amnezia-vpn/amneziawg-tools/tree/v3.1.20260812). See the [Go implementation license](licenses/amneziawg-go.txt), [tools license](licenses/amneziawg-tools.txt) and upstream Dockerfile.
* The DNS binary uses the upstream transport and buffer packages of [mosdns v5.3.4](https://github.com/IrineSistiana/mosdns/tree/v5.3.4) and the DNS matching engine from [AdGuard urlfilter v0.22.1](https://github.com/AdguardTeam/urlfilter/tree/v0.22.1). Both carry GPLv3 license texts.
* The frontend includes the button, toggle, and adapted sortable component from [Sakuga VFX](https://github.com/finktheartist/sakuga-vfx), copyright 2026 Justin Finkelman. The [MIT license](web/vendor/LICENSE) accompanies the files. The sortable wrapper supports application data, accessible controls and manual ordering.
* The Go toolchain license and notices from the direct and transitive linked modules are included under [licenses](licenses/). SQLite is distributed with go-sqlite3. Dependency versions and hashes are recorded in the root and DNS module manifests and sum files.
* Caddy and mvance/unbound are independent upstream images pulled by Compose. The Alpine package index and sources are available at [Alpine Linux](https://gitlab.alpinelinux.org/alpine/aports).
* AdGuard DNS Filter and StevenBlack hosts are downloaded separately at runtime from their upstream URLs. Their content is not bundled. See [AdGuard DNS filter](https://github.com/AdguardTeam/AdGuardSDNSFilter) and [StevenBlack hosts](https://github.com/StevenBlack/hosts) for source-specific notices.

The [release page](https://github.com/MeJIuFaRo/awg-webui/releases) provides source, build instructions and the dependency source bundle. Use the same version as the image tag. See [README](README.md) for the build steps.
