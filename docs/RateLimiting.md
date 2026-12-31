# Rate Limiting

The server can limit the requests of each IP address, of all visitors together, or both. A limit of `0` means no limit, which is the default.

| Flag | Description |
|------|-------------|
| `-ip-rate-limit` | Requests per second for each IP address |
| `-ip-rate-limit-burst` | How many of them may come at once (default: twice the rate) |
| `-rate-limit` | Requests per second, all visitors together |
| `-rate-limit-burst` | How many of them may come at once (default: twice the rate) |
| `-trusted-proxies` | Proxies whose word about the IP address of a visitor counts |

Only `/favicons` is limited. `/health` and `/metrics` always answer, so a busy server is not taken for a broken one.

## How It Works

Think of a bucket for each visitor. It holds as many tokens as the burst allows and is refilled at the given rate. Each request takes one token. With `-ip-rate-limit 10 -ip-rate-limit-burst 20`, a visitor can load 20 icons at once and after that 10 per second.

A request over the limit gets the status `429 Too Many Requests`. The header `Retry-After` says how many seconds to wait.

The limit of the visitor is checked first. Requests over that limit do not count for the limit of all visitors, so one of them cannot lock out the others.

IPv6 addresses are counted by network (/64), because a single connection usually has a whole network of them.

## Which Values to Use

A page can show many icons at once, so the burst matters more than the rate. Browsers and CDNs keep icons for `-browser-max-age` and `-cdn-smax-age`, which means that few requests of a normal visitor reach the server.

```bash
# A small website
./favicon-server -ip-rate-limit 5 -ip-rate-limit-burst 50

# A public service: each visitor and the whole server are limited
./favicon-server -ip-rate-limit 50 -ip-rate-limit-burst 200 -rate-limit 5000

# Internal use, or a proxy that does the limiting
./favicon-server
```

An icon from the cache costs about 0.02 ms of CPU time, a new one 2-20 ms. A limit is mostly there to keep someone from asking for the icons of thousands of new websites.

## Behind a Proxy

Behind nginx, Traefik or a CDN, all requests come from the address of the proxy. The real address of the visitor is in the header `X-Forwarded-For`, which the proxy adds to. But anyone can send this header, so the server only believes proxies that it knows:

| `-trusted-proxies` | Meaning |
|--------------------|---------|
| `private` (default) | Proxies on the same machine and on private networks, such as Docker and Kubernetes |
| `none` | None. For a server that visitors reach directly |
| `203.0.113.7,2001:db8::/32` | These addresses and networks. Add private networks if they are needed as well |

The server reads the header from the end, skips the trusted proxies and takes the first address that is not one of them. If there is no `X-Forwarded-For` header, it uses `X-Real-IP`.

**nginx on the same machine** needs no settings on the side of the server:

```nginx
location / {
    proxy_pass http://127.0.0.1:9090;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

**With a CDN** such as Cloudflare in front of nginx, the visitor for the server would be the CDN. Either let nginx find out the address (`set_real_ip_from` and `real_ip_header`), or list the networks of the CDN together with your own:

```bash
./favicon-server -ip-rate-limit 50 -trusted-proxies "127.0.0.1,173.245.48.0/20,103.21.244.0/22,..."
```

## Testing

```bash
./favicon-server -ip-rate-limit 5

for i in $(seq 1 20); do
  curl -s -o /dev/null -w "%{http_code}\n" "http://localhost:9090/favicons?domain=github.com"
done
# 200 for the first 10 requests, then 429
```

## Monitoring

```bash
curl -s http://localhost:9090/metrics | grep rate_limit
```

- `favicon_errors_by_type_total{type="rate_limit_ip"}` - requests over the limit of a visitor
- `favicon_errors_by_type_total{type="rate_limit_global"}` - requests over the limit of all visitors

If normal visitors get `429`, raise the burst first. If all visitors seem to share one limit, the server does not know your proxy: check `-trusted-proxies`.
