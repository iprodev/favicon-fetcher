import base64, concurrent.futures as cf, hashlib, io, json, subprocess, time, urllib.parse, urllib.request
from PIL import Image, ImageDraw
SITES = """google.com youtube.com facebook.com instagram.com x.com wikipedia.org reddit.com amazon.com yahoo.com tiktok.com linkedin.com netflix.com
microsoft.com office.com bing.com github.com gitlab.com bitbucket.org stackoverflow.com medium.com twitch.tv discord.com slack.com notion.so figma.com
trello.com atlassian.com dropbox.com spotify.com apple.com icloud.com paypal.com stripe.com shopify.com etsy.com ebay.com aliexpress.com walmart.com
target.com bestbuy.com cnn.com bbc.com bbc.co.uk nytimes.com theguardian.com washingtonpost.com reuters.com bloomberg.com forbes.com wsj.com lemonde.fr
spiegel.de svt.se dn.se aftonbladet.se expressen.se blocket.se sr.se skatteverket.se 1177.se ikea.com klarna.com volvocars.com digikala.com divar.ir
aparat.com varzesh3.com isna.ir khabaronline.ir filimo.com torob.com snapp.ir beytoote.com telewebion.com zoomit.ir virgool.io rudaw.net kurdistan24.net
go.dev pkg.go.dev rust-lang.org python.org docs.python.org nodejs.org npmjs.com react.dev vuejs.org angular.dev flutter.dev pub.dev dart.dev kotlinlang.org php.net
laravel.com docker.com hub.docker.com app.docker.com kubernetes.io cloudflare.com digitalocean.com hetzner.com aws.amazon.com azure.microsoft.com cloud.google.com
mail.google.com docs.google.com drive.google.com maps.google.com translate.google.com web.whatsapp.com whatsapp.com telegram.org web.telegram.org signal.org zoom.us
openai.com chatgpt.com huggingface.co kaggle.com arxiv.org nature.com nasa.gov gov.uk who.int un.org europa.eu booking.com airbnb.com tripadvisor.com uber.com
imdb.com steamcommunity.com store.steampowered.com epicgames.com roblox.com minecraft.net duckduckgo.com brave.com mozilla.org developer.mozilla.org opera.com
vercel.com netlify.com render.com fly.io railway.app heroku.com supabase.com postgresql.org mysql.com redis.io mongodb.com sqlite.org nginx.org apache.org
debian.org ubuntu.com archlinux.org fedoraproject.org kernel.org news.ycombinator.com lobste.rs dev.to hashnode.com substack.com wordpress.com wordpress.org
blogger.com tumblr.com pinterest.com quora.com baidu.com qq.com taobao.com weibo.com bilibili.com yandex.ru vk.com mail.ru naver.com kakao.com rakuten.co.jp
yahoo.co.jp mercadolibre.com globo.com uol.com.br torvalds.github.io golang.github.io pages.github.com example.com iana.org linear.app raycast.com tailwindcss.com
svelte.dev astro.build vite.dev bun.sh deno.com nextjs.org grafana.com prometheus.io sentry.io posthog.com plausible.io fontawesome.com dribbble.com behance.net
unsplash.com canva.com adobe.com 1password.com bitwarden.com proton.me tutanota.com fastmail.com archive.org letsencrypt.org eff.org موقع.وزارة-الاتصالات.مصر""".split()
def start(name, port):
    p = subprocess.Popen(["./"+name, "-addr", f"127.0.0.1:{port}", "-cache-dir", "/tmp/c-"+name, "-log-level", "debug"], stdout=open(f"/tmp/{name}.log","w"), stderr=subprocess.STDOUT)
    time.sleep(1); return p
def get(port, site, size):
    t = time.time()
    url = f"http://127.0.0.1:{port}/favicons?sz={size}&url={urllib.parse.quote(site)}"
    try:
        with urllib.request.urlopen(urllib.request.Request(url, headers={"Accept":"image/png"}), timeout=90) as r: body = r.read()
    except Exception as e: return None, time.time()-t, str(e)
    return body, time.time()-t, ""
def rss(p):
    s = open(f"/proc/{p.pid}/status").read()
    return {k: int(s.split(k+":")[1].split()[0])//1024 for k in ("VmHWM","VmRSS")}
result = {}
for name, port in (("old", 9001), ("new", 9002)):
    p = start(name, port)
    globe = {s: get(port, "localhost", s)[0] for s in (32, 64)}
    t = time.time()
    for size in (32, 64):
        with cf.ThreadPoolExecutor(24) as ex:
            for site, (body, took, err) in zip(SITES, ex.map(lambda s: get(port, s, size), SITES)):
                result[name, site, size] = (body, took, err or ("GLOBE" if body == globe[size] else ""))
    total = time.time()-t
    st = open(f"/proc/{p.pid}/stat").read().rsplit(")",1)[1].split()
    r = [result[name, s, 32] for s in SITES]
    lat = sorted(x[1] for x in r)
    print(f"## {name}: {total:.0f}s, cpu {(int(st[11])+int(st[12]))/100:.1f}s, memory {rss(p)}, globes {sum(x[2]=='GLOBE' for x in r)}, errors {sum(bool(x[2]) and x[2]!='GLOBE' for x in r)}, median {lat[len(lat)//2]:.2f}s, 90% {lat[int(len(lat)*.9)]:.2f}s, max {lat[-1]:.1f}s")
    if name == "new":
        m = urllib.request.urlopen(f"http://127.0.0.1:{port}/metrics").read().decode()
        print("\n".join(l for l in m.splitlines() if l.startswith(("favicon_icon","favicon_cand","favicon_errors"))))
        time.sleep(14); print("idle", rss(p))
    p.terminate()
for s in SITES:
    o, n = result["old", s, 32], result["new", s, 32]
    if o[2] or n[2] or n[1] > 5: print(f"{s:28} old {o[2] or 'ok':6} {o[1]:5.1f}s   new {n[2] or 'ok':6} {n[1]:5.1f}s")
W, H, COLS = 190, 86, 9
sheet = Image.new("RGB", (W*COLS, H*((len(SITES)+COLS-1)//COLS)), "white"); d = ImageDraw.Draw(sheet)
for i, s in enumerate(SITES):
    x, y = i%COLS*W, i//COLS*H
    d.text((x+4, y+2), s.encode("ascii","replace").decode()[:28], fill="black")
    for j, (name, size) in enumerate((("old",32),("new",32),("old",64),("new",64))):
        body = result[name, s, size][0]
        if not body: continue
        try: im = Image.open(io.BytesIO(body)).convert("RGBA")
        except Exception: continue
        px = x+4+[0,0,38,106][j]; py = y+16+[0,34,0,0][j]
        bg = Image.new("RGBA", im.size, (225,235,245,255)); bg.alpha_composite(im); sheet.paste(bg.convert("RGB"), (px, py))
b = io.BytesIO(); sheet.save(b, "WEBP", quality=88)
data = base64.b64encode(b.getvalue()).decode()
print("SHEET", len(data))
for i in range(0, len(data), 3000): print("@@"+data[i:i+3000])

import glob
pages = {}
for f in glob.glob("/tmp/c-new/resolved/*"):
    r = json.loads(open(f,"rb").read().split(b"\n")[0]); pages[r["address"]] = r
print("DETAILS")
for f in sorted(glob.glob("/tmp/c-new/resized/*"), key=lambda f: json.loads(open(f,"rb").read().split(b"\n")[0])["page"]):
    r = json.loads(open(f,"rb").read().split(b"\n")[0])
    img = open(f,"rb").read().split(b"\n",1)[1]
    size = Image.open(io.BytesIO(img)).size[0] if img else 0
    final = pages.get(r["page"],{}).get("url","")
    print("D", r["page"], size, "natural", r.get("natural",0), r.get("source","-")[:140], "" if final == r["page"] else "-> "+final[:90])
for site in ["openai.com","signal.org","aparat.com","redis.io","pkg.go.dev","hub.docker.com","app.docker.com","bilibili.com","docs.google.com","imdb.com","vk.com","maps.google.com","mail.google.com","go.dev"]:
    r = pages.get("https://"+site+"/")
    print("P", site, r and r.get("url"), json.dumps(r and r.get("icons")))
for f in glob.glob("/tmp/c-new/orig/*"):
    b = open(f,"rb").read(); h, _, body = b.partition(b"\n"); a = json.loads(h)["address"]
    if any(x in a for x in ("openai.com","signal.org")) and body[:200].lstrip()[:1] == b"<": print("F", a, body[:3500].decode("utf8","replace").replace("\n"," "))
bad = [s for s in SITES if result["new", s, 32][2]]
print("LOG")
for l in open("/tmp/new.log"):
    if any(b in l for b in bad) and "INFO" not in l: print(l.rstrip()[:260])
