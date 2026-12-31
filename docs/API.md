# API

The server listens on `http://localhost:9090` by default.

## GET /favicons

Returns the icon of a website.

### Parameters

| Parameter | Default | Description |
|-----------|---------|-------------|
| `url` | - | Address of a page, e.g. `https://example.com/page`. Without a scheme, `https://` is added |
| `domain` | - | Only the domain, e.g. `example.com`. Used if there is no `url` |
| `sz` or `size` | 32 | Size in pixels. Values outside of 16-256 are moved to the nearest limit |

International names such as `مثال.ایران` can be used as they are. Remember to encode the address if it has parameters of its own:

```bash
curl -G "http://localhost:9090/favicons" --data-urlencode "url=https://example.com/?a=1&b=2"
```

### Request headers

| Header | Description |
|--------|-------------|
| `Accept` | Formats that the client can show, see [Formats](#formats) |
| `If-None-Match` | `ETag` of the icon that the client has |
| `If-Modified-Since` | `Last-Modified` of the icon that the client has |

### Answers

| Status | Meaning |
|--------|---------|
| 200 | An icon. If the website has none, does not answer or cannot be visited, it is a default icon (a globe) |
| 304 | The client already has this icon |
| 405 | Only `GET` and `HEAD` are allowed |
| 429 | Over the [rate limit](RateLimiting.md). `Retry-After` says how many seconds to wait |

| Header | Description |
|--------|-------------|
| `Content-Type` | `image/png`, `image/webp` or `image/avif` |
| `Cache-Control` | How long the answer can be kept, see below |
| `Surrogate-Control`, `Expires` | The same for CDNs and for old clients |
| `ETag` | Changes when the icon changes |
| `Last-Modified` | When the icon changed. Not sent with the default icon |
| `Vary` | Always `Accept` |

How long an answer can be kept depends on what it is:

| Answer | `max-age` | `s-maxage` |
|--------|-----------|------------|
| Icon of the website | `-browser-max-age` | `-cdn-smax-age` |
| Default icon: the website has none, or the address is not a website | 1 hour | 1 hour |
| Default icon: the website does not answer at the moment | 5 minutes | 5 minutes |
| Old icon that is being checked, or whose website does not answer | 5 minutes | 5 minutes |

Shorter settings win.

### Formats

Icons below 64 pixels are PNG files if the client accepts PNG, directly or as `image/*` or `*/*`. At this size PNG is as small or almost as small as the other formats, and needs far less work on both sides. In all other cases the answer is the first of these that the client names: `image/avif`, `image/webp`, PNG. A weight of 0 (`image/avif;q=0`) means that the client does not want a format.

```bash
curl -H "Accept: image/avif,image/webp,*/*" "http://localhost:9090/favicons?domain=example.com&sz=32"    # PNG
curl -H "Accept: image/avif,image/webp,*/*" "http://localhost:9090/favicons?domain=example.com&sz=128"   # AVIF
curl -H "Accept: image/avif" "http://localhost:9090/favicons?domain=example.com&sz=32"                   # AVIF
```

## GET /health

Returns `200` and `{"status":"ok"}` as long as the server runs. It is never rate limited.

## GET /metrics

Returns metrics in the text format of Prometheus. It is never rate limited, so do not make it public.

| Metric | Type | Description |
|--------|------|-------------|
| `favicon_build_info{version}` | gauge | Version of the server |
| `favicon_uptime_seconds` | gauge | Time since the start |
| `favicon_requests_total` | counter | Requests answered |
| `favicon_requests_in_flight` | gauge | Requests being answered |
| `favicon_requests_by_status_total{status,code}` | counter | Requests answered, by status |
| `favicon_request_duration_milliseconds{path}` | histogram | Time to answer a request. The path is `/favicons`, `/health`, `/metrics` or `other` |
| `favicon_cache_hits_total` | counter | Icons served without visiting a website |
| `favicon_cache_hits_by_tier_total{tier}` | counter | The same, from `memory` and from `disk` |
| `favicon_cache_misses_total` | counter | Requests that waited for a website |
| `favicon_cache_hit_rate` | gauge | Part of the icons served without visiting a website |
| `favicon_cache_size_bytes` | gauge | Size of the disk cache at the last cleaning |
| `favicon_cache_evictions_total` | counter | Files removed from the disk cache |
| `favicon_icon_fetches_total` | counter | Icons downloaded |
| `favicon_icon_fetch_errors_total` | counter | Icons that could not be downloaded |
| `favicon_candidates_found_total` | counter | Icons named by web pages |
| `favicon_candidates_processed_total` | counter | Icons that were tried |
| `favicon_errors_total` | counter | Errors of any type |
| `favicon_errors_by_type_total{type}` | counter | `rate_limit_ip`, `rate_limit_global`, `icon_fetch`, `icon_unusable` |

## Where icons come from

1. The icons that the page names with `<link rel="icon">` and `<link rel="apple-touch-icon">`. SVG files are tried first, then the smallest icon that is large enough, then the largest of the others. Icons for dark pages are tried last
2. The icons that the front page names, if the page names none
3. `/favicon.ico`, if there is nothing yet or only something smaller than requested
4. The same for the main domain, if a subdomain has no icon at all: `example.com` for `app.example.com`. Names that many share, such as `github.io` and `co.uk`, do not count

If a website cannot be reached over HTTPS, HTTP is tried, and the other way round.

If a page leads to another server for signing in, such as `accounts.google.com` for `docs.google.com`, the `/favicon.ico` of the requested server comes first.

A file that is broken, blank or in fact a web page is skipped. Text in SVG files is drawn with the Go fonts, which have Latin, Greek and Cyrillic letters. A file with other text, such as emoji, is skipped too, so that the next icon is used.

## Examples

### HTML

```html
<img src="http://localhost:9090/favicons?domain=example.com&sz=32"
     srcset="http://localhost:9090/favicons?domain=example.com&sz=64 2x"
     alt="" width="32" height="32" loading="lazy">
```

### Browser extension

```javascript
chrome.bookmarks.getRecent(10, (bookmarks) => {
  for (const { url } of bookmarks) {
    const icon = `http://localhost:9090/favicons?sz=16&url=${encodeURIComponent(url)}`;
    // Show the icon
  }
});
```

## Troubleshooting

**The answer is a globe although the website has an icon.** Start the server with `-log-level debug`. It then says for each file why it was not used. Some websites do not answer to programs at all.

**An icon is out of date.** The website is asked after `-cache-ttl`, and browsers keep the icon for `-browser-max-age`. To start over, delete the cache directory.

**The server uses more memory than expected.** Set `GOMEMLIMIT`, or a memory limit for the container. `-memory-cache-bytes` only limits the stored icons. While new icons are being made, 100-200 MB are normal without a limit, and they are returned a few seconds later.
