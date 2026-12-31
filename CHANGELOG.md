# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.1.0] - 2026-12-31

Large parts of the server are new. All options, addresses and metrics still work as before. The files in the cache directory have a new format: old ones are not used any more and are removed by themselves.

Compared to 1.0.5, with 400 websites on two cores: 40,000 instead of 800 stored icons per second, 10 times less CPU time for a new icon of 32 pixels, 40% of the requests to websites, and 40 MB instead of 185 MB of memory when idle.

### Added

- A cache in memory (`-memory-cache-bytes`, 8 MB by default)
- `-trusted-proxies` for the proxies whose `X-Forwarded-For` header is believed
- `-version`, and the variable `CACHE_DIR`
- Icons inside a page (`data:`), BMP files, pictures and text inside SVG files, international domain names
- Icons in the right shape: they were stretched if they were not square
- `Retry-After` for requests over the rate limit, and answers to `If-Modified-Since`
- The memory limit of a container is respected
- Tests for everything below

### Changed

- Icons below 64 pixels are sent as PNG to browsers that accept AVIF and WebP as well. They are as small or almost as small, and need much less work. Clients that accept nothing but AVIF or WebP still get it
- Old icons are served at once while the website is asked in the background whether they have changed
- The answers "no icon" and "website is down" are remembered: for up to 6 hours and for 5 minutes
- An icon is kept for a week if its website is down or has lost it
- `immutable` and the full `max-age` are only sent with the real icon of a website. The default icon is cached for an hour, or for 5 minutes after an error
- SVG files are drawn by a current version of resvg that is translated to Go: it starts at once, and each file has a limit on time and memory
- The binary is larger (33 MB instead of 11 MB), and building it needs more memory. See the README
- Unknown paths share one label in the metrics

### Fixed

- Some broken SVG files stopped all SVG files and the default icon from being drawn until the next start
- A temporary error of a website was cached for a day
- Stored icons were not served without DNS
- When the first visitor who waited for an icon left, all others got the default icon
- `/favicon.ico` files that are PNG or SVG, SVG files with a query, without extension or with a comment at the start
- Icons of websites that redirect to another address, or to a page for signing in
- SVG files with CSS variables or Display P3 colors were drawn black
- Subdomains got the icon of the main domain if that was larger, and websites on `co.uk`, `github.io` and the like that of the whole domain
- Connections to websites were never closed
- `/health` was rate limited
- Builds with `noavif` sent WebP files as AVIF
- Cache, download and candidate metrics were always 0
- Broken ICO files caused a panic

### Security

- Files cannot use unlimited memory any more: a PNG file of 1 MB could take 1 GB
- A page cannot cause thousands of requests to other websites any more
- The rate limit for each IP address could be avoided with a made-up `X-Forwarded-For` header, and one visitor could use up the limit for all
- Visitors cannot add lines to the log and to the metrics any more
- SVG files cannot include other files of the server any more
- Go 1.27 and current versions of all libraries

## [1.0.0] - 2025-12-03

### Added

- **Core Features**
  - HTTP service for fetching and serving website favicons
  - Smart favicon discovery from HTML `<link>` tags
  - Support for Apple Touch Icons
  - Fallback to `/favicon.ico`
  - Configurable output size (16-256 pixels)

- **Input Format Support**
  - ICO (with multi-resolution support)
  - SVG (high-quality rasterization)
  - PNG
  - JPEG
  - GIF
  - WebP
  - AVIF
  - BMP

- **Output Format Support**
  - PNG (default)
  - WebP (via Accept header)
  - AVIF (via Accept header, best compression)

- **Caching**
  - 3-tier cache system (original, resized, fallback)
  - Configurable TTL
  - ETag and Last-Modified support
  - Conditional requests (304 Not Modified)
  - Automatic cache cleanup (janitor)
  - Maximum cache size limit

- **Security**
  - SSRF protection
  - Private IP blocking (RFC 1918)
  - Localhost/loopback blocking
  - DNS rebinding prevention
  - Scheme validation (HTTP/HTTPS only)
  - Redirect limits (max 8)
  - Request timeout (12s)
  - Size limits (4MB images, 1MB HTML)

- **Performance**
  - Request deduplication (singleflight pattern)
  - Token bucket rate limiting (global and per-IP)
  - HTTP/2 support
  - Gzip response support

- **Observability**
  - Prometheus-compatible metrics endpoint
  - Structured logging with configurable levels
  - Health check endpoint

- **Deployment**
  - Docker support with multi-arch images (amd64, arm64)
  - Docker Compose configuration
  - Graceful shutdown
  - GitHub Actions CI/CD
  - Pre-built binaries for Linux, macOS, Windows

### Technical Details

- Built with Go 1.22+
- Uses tdewolff/canvas for SVG rendering
- Uses gen2brain/avif for AVIF support
- Uses kolesa-team/go-webp for WebP support
- Zero external runtime dependencies (static binary)

[Unreleased]: https://github.com/iprodev/Favicon-Fetcher/compare/v1.1.0...main
[1.1.0]: https://github.com/iprodev/Favicon-Fetcher/compare/v1.0.5...v1.1.0
[1.0.0]: https://github.com/iprodev/Favicon-Fetcher/releases/tag/v1.0.0
