# Deployment

- [What the Server Needs](#what-the-server-needs)
- [Docker](#docker)
- [Kubernetes](#kubernetes)
- [systemd](#systemd)
- [Reverse Proxy](#reverse-proxy)
- [Monitoring](#monitoring)
- [Checklist](#checklist)
- [Troubleshooting](#troubleshooting)

## What the Server Needs

| | |
|-|-|
| CPU | Half a core is enough for thousands of stored icons per second. A new icon takes 2-20 ms |
| Memory | 40 MB when idle, 100-200 MB while many new icons are made. A limit of 256 MB is enough on 2-4 cores, even if someone sends files made to use memory. Use 512 MB on larger computers |
| Disk | About 25 KB for each website |
| Network | DNS, and connections to ports 80 and 443 of any website |

If the container or service has a memory limit, the server stays below it by itself. Otherwise you can set one with the variable `GOMEMLIMIT`, e.g. `200MiB`.

The cache can be deleted at any time. The server then asks all websites again.

## Docker

```bash
docker run -d \
  --name favicon-server \
  --restart unless-stopped \
  -p 9090:9090 \
  -v favicon-cache:/app/cache \
  --memory 256m \
  --log-opt max-size=10m --log-opt max-file=3 \
  ghcr.io/iprodev/favicon-fetcher:latest \
  -addr :9090 \
  -cache-dir /app/cache \
  -max-cache-size-bytes 10737418240 \
  -ip-rate-limit 50 -ip-rate-limit-burst 200

curl http://localhost:9090/health
```

Options after the name of the image replace the default ones, so `-addr` and `-cache-dir` have to be repeated.

The server runs as the user 1000. A directory of the host has to belong to that user (`chown 1000:1000 /var/cache/favicons`); for a named volume, Docker takes care of it.

With Docker Compose, using the [docker-compose.yml](../docker-compose.yml) of this project:

```bash
docker compose up -d
docker compose logs -f
docker compose down      # add -v to delete the cache as well
```

To build the image yourself, the computer needs about 5 GB of free memory:

```bash
docker build -t favicon-fetcher .
```

## Kubernetes

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: favicon-server
spec:
  replicas: 2
  selector:
    matchLabels:
      app: favicon-server
  template:
    metadata:
      labels:
        app: favicon-server
    spec:
      securityContext:
        runAsNonRoot: true
        runAsUser: 1000
        fsGroup: 1000
      containers:
      - name: favicon-server
        image: ghcr.io/iprodev/favicon-fetcher:latest
        args:
        - -addr=:9090
        - -cache-dir=/app/cache
        - -max-cache-size-bytes=2147483648
        - -ip-rate-limit=50
        - -ip-rate-limit-burst=200
        ports:
        - name: http
          containerPort: 9090
        resources:
          requests:
            cpu: 100m
            memory: 128Mi
          limits:
            memory: 256Mi
        livenessProbe:
          httpGet:
            path: /health
            port: http
          periodSeconds: 30
        readinessProbe:
          httpGet:
            path: /health
            port: http
          periodSeconds: 10
        securityContext:
          allowPrivilegeEscalation: false
          readOnlyRootFilesystem: true
        volumeMounts:
        - name: cache
          mountPath: /app/cache
      volumes:
      - name: cache
        emptyDir:
          sizeLimit: 3Gi
---
apiVersion: v1
kind: Service
metadata:
  name: favicon-server
spec:
  selector:
    app: favicon-server
  ports:
  - name: http
    port: 80
    targetPort: http
```

Each pod has a cache of its own here, which is lost when the pod is replaced. To keep it, use a StatefulSet with a volume for each pod. Several servers can also share one directory (`ReadWriteMany`), but network storage is much slower than asking a CDN in front of the pods.

`/metrics` is on the same port as the icons. Do not route it to the outside:

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: favicon-server
spec:
  ingressClassName: nginx
  rules:
  - host: favicons.example.com
    http:
      paths:
      - path: /favicons
        pathType: Exact
        backend:
          service:
            name: favicon-server
            port:
              name: http
  tls:
  - hosts: [favicons.example.com]
    secretName: favicon-tls
```

## systemd

```bash
sudo curl -L -o /usr/local/bin/favicon-server \
  https://github.com/iprodev/Favicon-Fetcher/releases/latest/download/favicon-server-linux-amd64
sudo chmod +x /usr/local/bin/favicon-server
```

`/etc/systemd/system/favicon-server.service`:

```ini
[Unit]
Description=Favicon Fetcher
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/favicon-server \
  -addr :9090 \
  -cache-dir /var/cache/favicons \
  -max-cache-size-bytes 10737418240 \
  -ip-rate-limit 50 -ip-rate-limit-burst 200
Restart=always

# Creates the user and /var/cache/favicons
DynamicUser=true
CacheDirectory=favicons

NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
MemoryMax=256M
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now favicon-server
sudo journalctl -u favicon-server -f
```

## Reverse Proxy

A proxy or a CDN in front of the server takes care of HTTPS. If it stores icons as well, most requests do not reach the server at all.

### nginx

```nginx
proxy_cache_path /var/cache/nginx/favicons keys_zone=favicons:10m max_size=1g inactive=7d use_temp_path=off;

upstream favicons {
    server 127.0.0.1:9090;
    keepalive 16;
}

server {
    listen 443 ssl;
    http2 on;
    server_name favicons.example.com;

    ssl_certificate     /etc/letsencrypt/live/favicons.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/favicons.example.com/privkey.pem;

    location = /favicons {
        proxy_pass http://favicons;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;

        # nginx stores one icon for each value of the Accept header (Vary).
        proxy_cache favicons;
        proxy_cache_lock on;
        proxy_cache_use_stale error timeout updating;
        add_header X-Cache-Status $upstream_cache_status;
    }

    # /health and /metrics are not public.
}
```

A new website can take up to 15 seconds, so do not set `proxy_read_timeout` below that (the default is 60 seconds).

The server believes the header `X-Forwarded-For` of proxies on the same machine and on private networks. For others, see [Rate Limiting](RateLimiting.md#behind-a-proxy).

### Cloudflare

- Set SSL/TLS to "Full (strict)"
- Cloudflare does not store addresses without a file extension by default. Add a cache rule that makes `/favicons` eligible for cache and uses the cache headers of the origin
- For such addresses Cloudflare ignores the header `Vary: Accept`: all browsers get the format that the first one asked for. Below 64 pixels that is PNG anyway. For larger icons, add a transform rule that sets the request header `Accept` to `*/*` (PNG for everyone) or to `image/webp`

## Monitoring

`prometheus.yml`:

```yaml
scrape_configs:
  - job_name: favicon-server
    scrape_interval: 15s
    static_configs:
      - targets: ['localhost:9090']
```

Useful queries:

```promql
# Icons per second
sum(rate(favicon_request_duration_milliseconds_count{path="/favicons"}[5m]))

# 95% of the requests take less than this many milliseconds
histogram_quantile(0.95, sum by (le) (rate(favicon_request_duration_milliseconds_bucket{path="/favicons"}[5m])))

# Part of the icons that come from the cache
rate(favicon_cache_hits_total[5m]) / (rate(favicon_cache_hits_total[5m]) + rate(favicon_cache_misses_total[5m]))

# Downloads that fail
rate(favicon_icon_fetch_errors_total[5m]) / rate(favicon_icon_fetches_total[5m])
```

All metrics are listed in the [API documentation](API.md#get-metrics).

## Checklist

- [ ] The cache has a limit (`-max-cache-size-bytes`) that fits the disk
- [ ] Each visitor has a limit (`-ip-rate-limit`), if the server is public
- [ ] The server knows its proxies (`-trusted-proxies`), if they are not on a private network
- [ ] `/metrics` cannot be reached from the outside
- [ ] The container or service has a memory limit
- [ ] Log files are rotated. `-log-level warn` turns off the line for each request

## Troubleshooting

**The server does not start.** The last line of the log says why. Usually the port is in use, or the cache directory cannot be written by the user of the server.

**All websites get a globe.** The server has no DNS or no access to the internet. Start it with `-log-level debug` to see the errors.

**Requests are slow.** Only new websites should be. Look at `favicon_cache_hit_rate`: if it is low, the cache is too small, or each request has a different address.

**All visitors get 429.** They share one limit, because the server does not know the proxy in front of it. See [Rate Limiting](RateLimiting.md#behind-a-proxy).

Bugs can be reported as [issues](https://github.com/iprodev/Favicon-Fetcher/issues).
