# Five ways to containerise the same static SvelteKit app

One static SvelteKit site. Five builds. Same source tree, same machine, same measuring tape.

Following the methodology of the main [three-way SSR benchmark](../three-way/README.md), this suite compares the build size, security posture, attack surface, and operational footprint of compiling static SvelteKit sites:

```bash
./run.sh
```

Flags:
- `--keep`: Leaves built Docker images in your daemon for inspection.
- `--no-scan`: Skips the Trivy/Grype vulnerability and package scan (fast mode).
- `<path>`: Pass any custom `@sveltejs/adapter-static` project directory to measure it.

---

## What it looks like on one machine

Measured on an Apple Silicon Mac on 2026-12-05 using `trivy` and Docker Desktop, Pokkum v1.4.0, every base freshly resolved:

| | Nginx (Debian) | Nginx (Alpine) | Caddy (Alpine) | Caddy (distroless) | Pokkum (`--strategy=static`) |
|---|---|---|---|---|---|
| Image size (MB) | 180.8 | 65.2 | 57.6 | 73.1 | **7.5** |
| OS packages | 151 | 71 | 32 | 7 | **3** |
| HIGH+CRITICAL CVEs | 183 | 39 | 64 | 29 | **0** |
| Shell in the image | yes | yes | yes | no | **no** |
| Base distribution | Debian GNU/Linux | Alpine Linux | Alpine Linux | distroless/base (Debian) | **chainguard/static** (libc-free) |
| PID 1 Process | nginx (master) | nginx (master) | caddy | caddy | **pokkum-static** (Go) |
| Precompressed sidecars (.br/.gz/.zst) | manual | manual | manual | manual | **automatic** (`precompressutils`) |
| Reproducible build | no (by construction) | no (by construction) | no (by construction) | no (by construction) | **yes** |
| SBOM / SLSA Provenance | no | no | no | no | **yes** |
| Lines of build & server config | 24 | 24 | 18 | 21 | **0** |

---

## What gets built

| Variant | What it represents |
|---|---|
| [`Dockerfile.nginx`](Dockerfile.nginx) | Standard Debian-based `nginx:latest` static hosting setup — the default in most web starter tutorials. |
| [`Dockerfile.alpine`](Dockerfile.alpine) | Tuned multi-stage `nginx:alpine` setup with dedicated server block handling SvelteKit routing. |
| [`Dockerfile.caddy`](Dockerfile.caddy) | Modern `caddy:alpine` static hosting setup using a Caddyfile. |
| [`Dockerfile.distroless`](Dockerfile.distroless) | The Dockerfile someone who has read about container security writes: Caddy's own statically-linked binary, extracted from `caddy:alpine` and run on `gcr.io/distroless/base-debian12` instead of Caddy's Alpine runtime — no shell, no package manager. Reuses the same [`Caddyfile`](Caddyfile) as the Caddy (Alpine) variant. **The actually-optimized comparison.** |
| `pokkum build --strategy=static` | Statically-linked Go PID 1 file server (`pokkum-static`) atop `cgr.dev/chainguard/static:latest`. Zero Dockerfile, zero Nginx/Caddy config. |

---

## Key Takeaways

1. **Size reduction**: Pokkum's static container image is **~7.5 MB** (composed of a compressed Go web server + static assets on a libc-free Chainguard static base). Compared to Alpine Nginx (~65 MB), Debian Nginx (~181 MB), and even Caddy extracted onto distroless (~73 MB), this represents an **88% to 96% reduction in disk and network transfer footprint**.
2. **Attack surface**: Traditional web server images require an underlying OS userland (`sh`, `apk`, `apt`, libc) which carries OS packages and CVE liability. Pokkum runs on `chainguard/static` with zero shell, zero package manager, and zero dynamic libraries. Extracting Caddy's static binary onto `distroless/base-debian12` gets rid of the shell and package manager too — proving that's achievable by hand — but distroless's base still carries glibc, openssl and their own CVE feed, which is why its OS package and CVE counts, while below the Alpine/Debian variants, don't reach zero the way Pokkum's chainguard/static base does.
3. **HTTP optimizations out-of-the-box**: Pokkum automatically generates `.br`, `.gz`, and `.zst` sidecars via `precompressutils` and serves them dynamically via `pokkum-static` with ETag and RFC 9110 conditional GET revalidation, requiring zero server configuration. Every Dockerfile variant, distroless included, either serves uncompressed or leaves compression to Caddy's on-the-fly CPU cost at request time.
