# Favicon Fetcher

A small, fast HTTP service that finds the icon of any website and serves it in the size and format you need.

[![Go Version](https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![CI](https://github.com/iprodev/Favicon-Fetcher/actions/workflows/ci.yml/badge.svg)](https://github.com/iprodev/Favicon-Fetcher/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/iprodev/Favicon-Fetcher)](https://github.com/iprodev/Favicon-Fetcher/releases)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

## Features

- **Finds the right icon** - `<link rel="icon">`, Apple touch icons, icons inside the page (`data:`), `/favicon.ico`, the front page and, for subdomains without an icon, the main domain
- **Reads every common format** - ICO, SVG, PNG, JPEG, GIF, WebP, AVIF and BMP, recognized by content, not by name
- **Serves PNG, WebP or AVIF** - whichever suits the `Accept` header and the size
- **Fast** - 40,000 icons per second from memory on two cores; stored icons never wait for a website
- **Light** - about 40 MB of memory when idle, and usually two short requests to each website per day
- **Keeps working** - an old icon is used for a week if its website is down, and errors are only remembered for minutes
- **Safe** - no access to private networks, and limits on the time, memory and requests that a website can cost
- **Ready for production** - rate limiting, Prometheus metrics, graceful shutdown, Docker images for amd64 and arm64

## Quick Start

### Using Docker

```bash
docker run -d -p 9090:9090 -v favicon-cache:/app/cache ghcr.io/iprodev/favicon-fetcher:latest
```

### Using Docker Compose

```bash
curl -O https://raw.githubusercontent.com/iprodev/Favicon-Fetcher/main/docker-compose.yml
docker compose up -d
```

### Download Binary

Download the latest release from [Releases](https://github.com/iprodev/Favicon-Fetcher/releases):

```bash
# Linux (amd64)
curl -LO https://github.com/iprodev/Favicon-Fetcher/releases/latest/download/favicon-server-linux-amd64
chmod +x favicon-server-linux-amd64
./favicon-server-linux-amd64

# macOS (Apple Silicon)
curl -LO https://github.com/iprodev/Favicon-Fetcher/releases/latest/download/favicon-server-darwin-arm64
chmod +x favicon-server-darwin-arm64
./favicon-server-darwin-arm64
```

### Build from Source

```bash
git clone https://github.com/iprodev/Favicon-Fetcher.git
cd Favicon-Fetcher
make build
./bin/favicon-server
```

The compiler needs several GB of memory, see [Build](#build).

## Usage

```bash
# By URL
curl "http://localhost:9090/favicons?url=https://dignitydash.com" -o favicon.png

# By domain
curl "http://localhost:9090/favicons?domain=dignitydash.com" -o favicon.png

# In another size (16-256 pixels)
curl "http://localhost:9090/favicons?url=https://dignitydash.com&sz=64" -o favicon.png

# As WebP or AVIF
curl -H "Accept: image/webp" "http://localhost:9090/favicons?url=https://dignitydash.com" -o favicon.webp
curl -H "Accept: image/avif" "http://localhost:9090/favicons?url=https://dignitydash.com" -o favicon.avif
```

| Endpoint | Description |
|----------|-------------|
| `GET /favicons` | The icon of a website |
| `GET /health` | Health check |
| `GET /metrics` | Prometheus metrics |

| Parameter | Default | Description |
|-----------|---------|-------------|
| `url` | - | Address of a page (e.g., `https://example.com/page`) |
| `domain` | - | Only the domain (e.g., `example.com`) |
| `sz` or `size` | 32 | Size in pixels (16-256) |

There is always an answer: a website without an icon gets a globe. See the [API documentation](docs/API.md) for details.

## Output Formats

| `Accept` header | Below 64 pixels | From 64 pixels |
|-----------------|-----------------|----------------|
| Browsers with AVIF (`image/avif,image/webp,...,*/*`) | PNG | AVIF |
| Browsers with WebP only | PNG | WebP |
| `*/*`, `image/*`, `image/png` or none | PNG | PNG |
| Only `image/avif` or only `image/webp` | that format | that format |

Small icons are sent as PNG on purpose: at 16 pixels PNG is the smallest format, and at 32 pixels AVIF saves about 400 bytes but takes 50 times as long to make. From 64 pixels, AVIF files are 60-80% smaller than PNG.

## Configuration

| Flag | Default | Description |
|------|---------|-------------|
| `-addr` | `:9090` | Listen address |
| `-port` | `9090` | Port number (alternative to `-addr`) |
| `-cache-dir` | `./cache` | Directory of the disk cache |
| `-cache-ttl` | `24h` | Time after which a website is asked whether its icon has changed |
| `-memory-cache-bytes` | `8388608` | Size of the memory cache (0=disabled) |
| `-max-cache-size-bytes` | `0` | Size of the disk cache (0=unlimited) |
| `-janitor-interval` | `30m` | How often to remove unused files from the disk cache (0=never) |
| `-browser-max-age` | `=cache-ttl` | How long browsers keep an icon |
| `-cdn-smax-age` | `=browser-max-age` | How long CDNs keep an icon |
| `-etag` | `true` | Enable ETag support |
| `-rate-limit` | `0` | Requests per second in total (0=unlimited) |
| `-rate-limit-burst` | `=2 × rate` | How many of them may come at once |
| `-ip-rate-limit` | `0` | Requests per second for each IP address (0=unlimited) |
| `-ip-rate-limit-burst` | `=2 × rate` | How many of them may come at once |
| `-trusted-proxies` | `private` | Proxies whose `X-Forwarded-For` header is believed, see [Rate Limiting](docs/RateLimiting.md) |
| `-log-level` | `info` | Log level (debug/info/warn/error) |
| `-version` | | Show the version and exit |

| Variable | Description |
|----------|-------------|
| `PORT` | Port number, if there is no `-addr` or `-port` |
| `CACHE_DIR` | Directory of the disk cache, if there is no `-cache-dir` |
| `GOMEMLIMIT` | Memory that the server should stay below, e.g. `200MiB`. In a container with a memory limit this is set by itself |
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` | Proxy for visiting websites |

**Development:**
```bash
./favicon-server -log-level debug -cache-ttl 1h
```

**Production:**
```bash
./favicon-server \
  -addr :80 \
  -cache-dir /var/cache/favicons \
  -max-cache-size-bytes 10737418240 \
  -rate-limit 1000 \
  -ip-rate-limit 100
```

See the [deployment guide](docs/Deployment.md) for Docker, Kubernetes, systemd and nginx.

## How the Cache Works

1. The first request for a website waits until its icon has been found and stored, at most 15 seconds.
2. After that the answer comes from memory or from disk, without asking anyone, not even DNS.
3. After `-cache-ttl` the old icon is still served at once, while the website is asked in the background whether it has changed. Mostly that takes two short requests and no image processing.
4. If a website does not answer, it is asked again after 5 minutes. Until then it gets the globe or, if it had an icon in the last week, that one. A website without an icon is asked again after a quarter of the TTL, at most 6 hours.

Files that have not been used for twice the TTL are removed.

## Security

- **SSRF protection** - every connection is checked when it is made, on the address that is really used. Redirects and DNS rebinding do not get around it
- **Only HTTP and HTTPS**, at most 8 redirects
- **Limits for each file** - 4 MB for icons, 1 MB for pages, 10 seconds, and 48 MB of memory for decoding, checked before anything is decoded
- **SVG in a sandbox** - 1 second, 48 MB of memory, no access to files or the network
- **Few requests** - at most 5 of the icons that a page names are tried, whatever it lists
- **Rate limits** that cannot be avoided with a made-up `X-Forwarded-For` header

## Monitoring

```bash
curl http://localhost:9090/health   # {"status":"ok"}
curl http://localhost:9090/metrics
```

The most useful metrics:

- `favicon_requests_total`, `favicon_requests_in_flight`, `favicon_request_duration_milliseconds`
- `favicon_cache_hits_total`, `favicon_cache_misses_total`, `favicon_cache_hit_rate`
- `favicon_cache_size_bytes`, `favicon_cache_evictions_total`
- `favicon_errors_by_type_total` - rate limits, failed downloads and unusable icons

## Architecture

```
Favicon-Fetcher/
├── cmd/
│   ├── server/          # The server
│   └── ico-test/        # Shows what the server makes of an icon file
├── internal/
│   ├── handler/         # HTTP requests: parameters, formats, caching headers
│   ├── icons/           # Finds, stores and refreshes the icons of websites
│   ├── discovery/       # Which icons a page names, and which to try first
│   ├── fetch/           # HTTP client with limits
│   ├── security/        # Addresses that may be visited
│   ├── cache/           # Memory cache, disk cache, shared work
│   ├── image/           # Decoding, scaling and encoding
│   ├── svg/             # SVG drawing with resvg, translated to Go
│   └── webtest/         # A small internet for tests
├── pkg/
│   ├── logger/
│   ├── metrics/
│   └── ratelimit/
└── tests/               # Tests against the running server
```

## Development

### Build

There are three kinds of builds. All of them are plain Go without cgo and make a single file without dependencies.

| Command | AVIF | Compiler memory |
|---------|------|-----------------|
| `make build` | Translated to Go. This is what the releases contain | 4.5 GB |
| `go build ./cmd/server` | Runs as WebAssembly. The first AVIF icon takes a second, and each needs more memory | 3 GB |
| `go build -tags noavif ./cmd/server` | None. Half the size | 3 GB |

On a computer with less memory, `GOGC=20 make build` needs about 40% less and takes twice as long.

### Test

```bash
make test               # unit tests
make test-integration   # tests against the running server
make bench              # benchmarks
make lint               # requires golangci-lint 2
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for more, and [CHANGELOG.md](CHANGELOG.md) for what has changed.

## License

MIT License - see [LICENSE](LICENSE) for details. The licenses of the libraries in the SVG engine are in [internal/svg/engine/LICENSES.txt](internal/svg/engine/LICENSES.txt).

## Acknowledgments

- [resvg](https://github.com/linebender/resvg) - SVG drawing
- [wasm2go](https://github.com/ncruces/wasm2go) - translation of WebAssembly to Go
- [gen2brain/avif](https://github.com/gen2brain/avif) - AVIF
- [nativewebp](https://github.com/HugoSmits86/nativewebp) - WebP encoding
- [golang.org/x/image](https://pkg.go.dev/golang.org/x/image) - scaling, WebP decoding and the Go fonts
