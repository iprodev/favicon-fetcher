# Image Quality

How the server turns the files of websites into icons, and why it does it this way.

## Choosing the Picture

An ICO file usually has several pictures. The server takes the one that fits the requested size best:

1. Large enough comes before too small. If all are too small, the largest one is best
2. More colors come before fewer: 32-bit before 8-bit before 4-bit
3. Of the rest, the closest size

If a picture is broken or blank, the next one is used. Transparency works for all kinds: the alpha channel of 32-bit pictures, PNG pictures, and the mask of older ones.

Between files, the server prefers SVG, then the smallest icon that is large enough. It only scales up if a website has nothing larger. See [API](API.md#where-icons-come-from).

## Scaling

An icon keeps its shape. If it is not square, it is centered on a transparent square.

Scaling uses the Catmull-Rom filter, which keeps edges sharp. Pictures that are much larger than needed are first reduced by averaging blocks of pixels. That looks the same (the difference is about 0.1 of 255 steps) and takes half the time.

Colors are not changed: half-transparent pixels keep their color, and lossy WebP files are converted with the right brightness.

## SVG

SVG files are drawn by [resvg](https://github.com/linebender/resvg) in the requested size, so they are always sharp. The Rust code is compiled to WebAssembly and translated to Go. That needs no cgo and gives each file fixed limits: 1 second and 48 MB of memory.

- Pictures inside the file are drawn. References to other files are ignored
- Text is drawn with the Go fonts (Latin, Greek and Cyrillic). If a file has other text, such as emoji, the next icon of the website is used
- `currentColor` is a dark gray
- CSS variables work, with the values for light pages. Rules for dark pages are left out
- Display P3 colors, which design tools like to use, are converted to sRGB

## Output

Measured on 471 real icons:

- At 16 pixels, PNG files are the smallest of all
- At 32 pixels, a PNG file has 1.3 KB and takes 0.1 ms to make. An AVIF file has 0.9 KB and takes 5 ms
- From 64 pixels, AVIF files are 60-80% smaller than PNG. They take 15 ms and more

This is why browsers get PNG below 64 pixels and AVIF or WebP from there on. PNG and WebP files are lossless. AVIF files have quality 75 of 100 and full color resolution, so that thin colored lines stay sharp.

An icon is only made once for each size and format. When the website is asked again and the file is still the same, the stored icon stays.

## Trying a File

```bash
go run ./cmd/ico-test -file favicon.ico -size 32
# ✅ favicon.ico: the best picture for this size has 48 pixels
# 💾 favicon.ico.test.png: 32x32, 1234 bytes
```

It works with all formats that the server reads. To see why the server does not use an icon, start it with `-log-level debug`.

## Benchmarks

```bash
go test -run - -bench . ./internal/image ./internal/svg
```
