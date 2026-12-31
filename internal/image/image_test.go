package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	xdraw "golang.org/x/image/draw"

	"faviconsvc/internal/svg"
)

var update = flag.Bool("update", false, "draw default.png again")

var (
	red     = color.NRGBA{255, 0, 0, 255}
	green   = color.NRGBA{0, 255, 0, 255}
	blue    = color.NRGBA{0, 0, 255, 255}
	nothing = color.NRGBA{}
)

func filled(width, height int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func encoded(t testing.TB, encode func(*bytes.Buffer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := encode(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func asPNG(t testing.TB, img image.Image) []byte {
	return encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, img) })
}

// ico builds an ICO file. The size in its directory is left out, as it is often wrong.
func ico(pictures ...[]byte) []byte {
	file := []byte{0, 0, 1, 0, byte(len(pictures)), 0}
	at := icoHeader + icoEntry*len(pictures)
	for _, p := range pictures {
		entry := make([]byte, icoEntry)
		binary.LittleEndian.PutUint32(entry[8:], uint32(len(p)))
		binary.LittleEndian.PutUint32(entry[12:], uint32(at))
		file = append(file, entry...)
		at += len(p)
	}
	return append(file, bytes.Join(pictures, nil)...)
}

// dib builds a bitmap of one color as it is in an ICO file. The mask makes the
// left half transparent.
func dib(side, bits int, c color.NRGBA, mask bool) []byte {
	b := make([]byte, dibHeader)
	binary.LittleEndian.PutUint32(b, dibHeader)
	binary.LittleEndian.PutUint32(b[4:], uint32(side))
	binary.LittleEndian.PutUint32(b[8:], uint32(side*2))
	b[12] = 1
	binary.LittleEndian.PutUint16(b[14:], uint16(bits))
	if bits <= 8 { // the last color of the palette is c
		palette := make([]byte, 4<<bits)
		copy(palette[len(palette)-4:], []byte{c.B, c.G, c.R, 0})
		b = append(b, palette...)
	}
	row := make([]byte, (side*bits+31)/32*4)
	for x := range side {
		switch bits {
		case 32:
			copy(row[4*x:], []byte{c.B, c.G, c.R, c.A})
		case 24:
			copy(row[3*x:], []byte{c.B, c.G, c.R})
		case 16:
			binary.LittleEndian.PutUint16(row[2*x:], uint16(c.R>>3)<<10|uint16(c.G>>3)<<5|uint16(c.B>>3))
		}
	}
	if bits <= 8 {
		for i := range row {
			row[i] = 0xff
		}
	}
	b = append(b, bytes.Repeat(row, side)...)
	if mask {
		row := make([]byte, (side+31)/32*4)
		for x := range side / 2 {
			row[x/8] |= 0x80 >> (x % 8)
		}
		b = append(b, bytes.Repeat(row, side)...)
	}
	return b
}

// bmp turns a bitmap into a BMP file.
func bmp(dib []byte) []byte {
	height := binary.LittleEndian.Uint32(dib[8:])
	dib = bytes.Clone(dib)
	binary.LittleEndian.PutUint32(dib[8:], height/2)
	file := append([]byte("BM"), make([]byte, bmpHeader-2)...)
	pixels := bmpHeader + dibHeader
	if bits := dib[14]; bits <= 8 {
		pixels += 4 << bits
	}
	binary.LittleEndian.PutUint32(file[10:], uint32(pixels))
	return append(file, dib...)
}

// lossyWebP is a red 16x16 picture. Nothing in Go writes this kind.
var lossyWebP, _ = base64.StdEncoding.DecodeString("UklGRjwAAABXRUJQVlA4IDAAAADQAQCdASoQABAAAUAmJaACdLoB+AADsAD+8ut//NgVzXPv9//S4P0uD9Lg/9KQAAA=")

func mustRender(t testing.TB, file []byte, size int) *image.NRGBA {
	t.Helper()
	icon, _, err := Render(context.Background(), file, size)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if icon.Rect != image.Rect(0, 0, size, size) {
		t.Fatalf("icon is %v, want %d pixels", icon.Rect, size)
	}
	return icon
}

func wantPixel(t *testing.T, img *image.NRGBA, x, y int, want color.NRGBA) {
	t.Helper()
	got := img.NRGBAAt(x, y)
	near := func(a, b uint8) bool { return max(a, b)-min(a, b) <= 6 }
	if want.A == 0 && got.A == 0 {
		return
	}
	if !near(got.R, want.R) || !near(got.G, want.G) || !near(got.B, want.B) || !near(got.A, want.A) {
		t.Errorf("pixel %d,%d is %v, want %v", x, y, got, want)
	}
}

func TestRenderFormats(t *testing.T) {
	square := filled(20, 20, red)
	paletted := image.NewPaletted(square.Rect, color.Palette{red})
	deep := image.NewNRGBA64(square.Rect)
	for y := range 20 {
		for x := range 20 {
			deep.Set(x, y, red)
		}
	}
	files := map[string]struct {
		kind Kind
		file []byte
		side int
	}{
		"PNG":             {PNG, asPNG(t, square), 20},
		"PNG, palette":    {PNG, asPNG(t, paletted), 20},
		"PNG, 16 bit":     {PNG, asPNG(t, deep), 20},
		"JPEG":            {JPEG, encoded(t, func(b *bytes.Buffer) error { return jpeg.Encode(b, square, nil) }), 20},
		"GIF":             {GIF, encoded(t, func(b *bytes.Buffer) error { return gif.Encode(b, square, nil) }), 20},
		"WebP, lossless":  {WebP, encoded(t, func(b *bytes.Buffer) error { return nativewebp.Encode(b, square, nil) }), 20},
		"WebP, lossy":     {WebP, lossyWebP, 16},
		"BMP, 24 bit":     {BMP, bmp(dib(20, 24, red, false)), 20},
		"BMP, 32 bit":     {BMP, bmp(dib(20, 32, red, false)), 20},
		"BMP, 8 bit":      {BMP, bmp(dib(20, 8, red, false)), 20},
		"ICO with a PNG":  {ICO, ico(asPNG(t, square)), 20},
		"ICO, 32 bit":     {ICO, ico(dib(20, 32, red, false)), 20},
		"ICO, 24 bit":     {ICO, ico(dib(20, 24, red, false)), 20},
		"ICO, 16 bit":     {ICO, ico(dib(20, 16, red, false)), 20},
		"ICO, 8 bit":      {ICO, ico(dib(20, 8, red, false)), 20},
		"ICO, 4 bit":      {ICO, ico(dib(20, 4, red, false)), 20},
		"ICO, 1 bit":      {ICO, ico(dib(20, 1, red, false)), 20},
		"ICO, zero alpha": {ICO, ico(dib(20, 32, color.NRGBA{255, 0, 0, 0}, false)), 20},
		"SVG":             {SVG, []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"><path fill="red" d="M0 0h9v9H0"/></svg>`), 0},
	}
	if HasAVIF {
		icon, err := Encode(context.Background(), square, AVIF)
		if err != nil {
			t.Fatal(err)
		}
		files["AVIF"] = struct {
			kind Kind
			file []byte
			side int
		}{AVIF, icon, 20}
	}
	for name, f := range files {
		t.Run(name, func(t *testing.T) {
			if kind := Detect(f.file); kind != f.kind {
				t.Errorf("Detect = %d, want %d", kind, f.kind)
			}
			for _, size := range []int{16, 20, 64} {
				icon, side, err := Render(context.Background(), f.file, size)
				if err != nil {
					t.Fatal(err)
				}
				if side != f.side {
					t.Errorf("natural size %d, want %d", side, f.side)
				}
				wantPixel(t, icon, size/2, size/2, red)
			}
		})
	}
}

func TestDetectOther(t *testing.T) {
	for _, file := range []string{"", "x", "<html>", "<!doctype html><svg></svg>", `{"icon":1}`, "\x89PN", "RIFF1234WAVE", "GIF8"} {
		if kind := Detect([]byte(file)); kind != Unknown {
			t.Errorf("Detect(%q) = %d", file, kind)
		}
		if _, _, err := Render(context.Background(), []byte(file), 32); !errors.Is(err, ErrUnsupported) {
			t.Errorf("Render(%q): %v", file, err)
		}
	}
}

func TestRenderKeepsShape(t *testing.T) {
	wide := mustRender(t, asPNG(t, filled(128, 32, red)), 64)
	wantPixel(t, wide, 32, 20, nothing)
	wantPixel(t, wide, 32, 32, red)
	wantPixel(t, wide, 32, 44, nothing)
	wantPixel(t, wide, 1, 32, red)
	wantPixel(t, wide, 62, 32, red)

	tall := mustRender(t, asPNG(t, filled(3, 1000, red)), 32)
	wantPixel(t, tall, 15, 16, red)
	wantPixel(t, tall, 4, 16, nothing)
}

func TestRenderLeavesExactSizeAlone(t *testing.T) {
	want := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for i := range want.Pix {
		want.Pix[i] = uint8(i * 7)
	}
	if got := mustRender(t, asPNG(t, want), 32); !bytes.Equal(got.Pix, want.Pix) {
		t.Error("an icon of the right size was changed")
	}
}

func TestRenderKeepsHalfTransparentColors(t *testing.T) {
	glass := color.NRGBA{200, 100, 50, 120}
	for _, side := range []int{16, 64, 300, 1000} {
		wantPixel(t, mustRender(t, asPNG(t, filled(side, side, glass)), 32), 16, 16, glass)
	}
}

// Large pictures take a short cut. It must not be visible.
func TestShrinkLooksTheSame(t *testing.T) {
	const side = 640
	src := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			c := color.NRGBA{uint8(x * 255 / side), uint8(y * 255 / side), 90, 255}
			if d := (x-320)*(x-320) + (y-320)*(y-320); d > 300*300 {
				c.A = 0
			} else if d < 100*100 {
				c = color.NRGBA{255, 255, 255, 255}
			}
			src.SetNRGBA(x, y, c)
		}
	}
	direct, short := image.NewRGBA(image.Rect(0, 0, 32, 32)), fit(src, 32)
	xdraw.CatmullRom.Scale(direct, direct.Rect, src, src.Rect, draw.Src, nil)
	want := straightAlpha(direct)
	for i := range short.Pix {
		if d := int(short.Pix[i]) - int(want.Pix[i]); short.Pix[i|3] > 32 && (d > 10 || d < -10) {
			t.Fatalf("byte %d: %d with the short cut, %d without", i, short.Pix[i], want.Pix[i])
		}
	}
}

func TestICOPicksTheBestPicture(t *testing.T) {
	file := ico(
		dib(16, 32, red, false),
		dib(32, 4, nothing, false),
		dib(32, 32, green, false),
		asPNG(t, filled(128, 128, blue)),
	)
	for size, want := range map[int]struct {
		c    color.NRGBA
		side int
	}{16: {red, 16}, 24: {green, 32}, 32: {green, 32}, 48: {blue, 128}, 128: {blue, 128}, 256: {blue, 128}} {
		icon, side, err := Render(context.Background(), file, size)
		if err != nil {
			t.Fatal(err)
		}
		if side != want.side {
			t.Errorf("size %d uses the picture of %d pixels, want %d", size, side, want.side)
		}
		wantPixel(t, icon, size/2, size/2, want.c)
	}
}

func TestICOMask(t *testing.T) {
	for _, bits := range []int{1, 4, 8, 16, 24} {
		icon := mustRender(t, ico(dib(32, bits, red, true)), 32)
		wantPixel(t, icon, 8, 16, nothing)
		wantPixel(t, icon, 24, 16, red)
	}
}

func TestICOBroken(t *testing.T) {
	overflow := ico(dib(16, 32, red, false))
	binary.LittleEndian.PutUint32(overflow[14:], 0x20)
	binary.LittleEndian.PutUint32(overflow[18:], 0xfffffff0) // plus the length this is a small number again

	good := asPNG(t, filled(32, 32, green))
	tests := []struct {
		name string
		file []byte
		want error
	}{
		{"offset that wraps around", overflow, ErrUnsupported},
		{"only a header", []byte{0, 0, 1, 0}, ErrUnsupported},
		{"no pictures", []byte{0, 0, 1, 0, 0, 0}, ErrUnsupported},
		{"missing directory", []byte{0, 0, 1, 0, 200, 0, 1, 2, 3}, ErrUnsupported},
		{"cut off bitmap", ico(dib(32, 32, red, false)[:900]), ErrUnsupported},
		{"negative width", ico(func() []byte { b := dib(16, 32, red, false); b[7] = 0xff; return b }()), ErrUnsupported},
		{"unknown bit depth", ico(func() []byte { b := dib(16, 32, red, false); b[14] = 7; return b }()), ErrUnsupported},
		{"a broken picture next to a good one", ico(dib(32, 32, red, false)[:900], good), nil},
		{"an empty picture next to a good one", ico(dib(32, 32, nothing, false), good), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			icon, _, err := Render(context.Background(), tt.file, 32)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error is %v, want %v", err, tt.want)
			}
			if err == nil && tt.name == "a broken picture next to a good one" {
				wantPixel(t, icon, 16, 16, green)
			}
		})
	}
}

// Small files can claim to be huge. In v1.0.5 a 1 MB PNG took 1 GB of memory.
func TestTooLarge(t *testing.T) {
	bigPNG := asPNG(t, image.NewPaletted(image.Rect(0, 0, 8000, 8000), color.Palette{red}))
	wide := asPNG(t, image.NewPaletted(image.Rect(0, 0, 60000, 2), color.Palette{red}))

	bigBMP := bmp(dib(16, 32, red, false))
	binary.LittleEndian.PutUint32(bigBMP[bmpHeader+4:], 7000)
	binary.LittleEndian.PutUint32(bigBMP[bmpHeader+8:], 7000)

	bigGIF := encoded(t, func(b *bytes.Buffer) error { return gif.Encode(b, filled(2, 2, red), nil) })
	binary.LittleEndian.PutUint16(bigGIF[6:], 8000)
	binary.LittleEndian.PutUint16(bigGIF[8:], 8000)

	// The extended header says 16x16, the picture inside says 16383x16383.
	inside := bytes.Clone(lossyWebP[12:])
	copy(inside[8+6:], []byte{0xff, 0x3f, 0xff, 0x3f})
	bigWebP := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00\x0f\x00\x00\x0f\x00\x00"), inside...)
	binary.LittleEndian.PutUint32(bigWebP[4:], uint32(len(bigWebP)-8))

	bigJPEG := encoded(t, func(b *bytes.Buffer) error { return jpeg.Encode(b, filled(16, 16, red), nil) })
	frame := bytes.Index(bigJPEG, []byte{0xff, 0xc0})
	binary.BigEndian.PutUint16(bigJPEG[frame+5:], 4000)
	binary.BigEndian.PutUint16(bigJPEG[frame+7:], 4000)

	for name, file := range map[string][]byte{
		"PNG": bigPNG, "wide PNG": wide, "BMP": bigBMP, "GIF": bigGIF, "WebP": bigWebP, "JPEG": bigJPEG, "ICO": ico(bigPNG),
	} {
		t.Run(name, func(t *testing.T) {
			allocated := testing.AllocsPerRun(1, func() {
				if _, _, err := Render(context.Background(), file, 32); !errors.Is(err, ErrTooLarge) {
					t.Errorf("error is %v, want ErrTooLarge", err)
				}
			})
			t.Logf("%d byte file refused after %.0f allocations", len(file), allocated)
		})
	}
}

func TestAVIFTooLargeInside(t *testing.T) {
	if !HasAVIF {
		t.Skip("built without AVIF")
	}
	file, err := Encode(context.Background(), filled(32, 32, red), AVIF)
	if err != nil {
		t.Fatal(err)
	}
	if w, h, err := avifSize(file); err != nil || w != 32 || h != 32 {
		t.Fatalf("avifSize = %d, %d, %v", w, h, err)
	}
	// The sequence header starts with type 1 and a size: 0a, length. Its first
	// ten bits are the profile, two flags and the level; two numbers of 4 bits follow.
	at := bytes.Index(file, []byte("mdat"))
	at += 4 + bytes.IndexByte(file[at+4:], 0x0a)
	header := file[at+2:]
	header[1] |= 0x3f // both numbers become 15: up to 65536 pixels
	header[2] |= 0xc0
	if _, _, err := Render(context.Background(), file, 32); !errors.Is(err, ErrTooLarge) {
		t.Errorf("error is %v, want ErrTooLarge", err)
	}
	for _, broken := range [][]byte{file[:40], file[:at], bytes.Replace(file, []byte("av01"), []byte("grid"), 1), bytes.Replace(file, []byte("ftypavif"), []byte("ftypavis"), 1)} {
		if _, _, err := Render(context.Background(), broken, 32); !errors.Is(err, ErrUnsupported) {
			t.Errorf("broken file: error is %v, want ErrUnsupported", err)
		}
	}
}

func TestBlank(t *testing.T) {
	white := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"><path fill="#fff" d="M0 0h9v9H0"/></svg>`
	black := strings.Replace(white, "#fff", "#000", 1)
	for name, file := range map[string][]byte{
		"transparent PNG": asPNG(t, filled(16, 16, nothing)),
		"one pixel":       asPNG(t, filled(1, 1, nothing)),
		"white SVG":       []byte(white),
		"empty SVG":       []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"/>`),
	} {
		if _, _, err := Render(context.Background(), file, 32); !errors.Is(err, ErrBlank) {
			t.Errorf("%s: error is %v, want ErrBlank", name, err)
		}
	}
	wantPixel(t, mustRender(t, []byte(black), 32), 16, 16, color.NRGBA{0, 0, 0, 255})
	wantPixel(t, mustRender(t, asPNG(t, filled(16, 16, color.NRGBA{255, 255, 255, 255})), 32), 16, 16, color.NRGBA{255, 255, 255, 255})
}

func TestRenderStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := memory.Acquire(context.Background(), maxMemory); err != nil {
		t.Fatal(err)
	}
	defer memory.Release(maxMemory)
	if _, _, err := Render(ctx, asPNG(t, filled(16, 16, red)), 32); !errors.Is(err, context.Canceled) {
		t.Errorf("error is %v, want context.Canceled", err)
	}
}

func TestDefault(t *testing.T) {
	file, err := os.ReadFile("default.svg")
	if err != nil {
		t.Fatal(err)
	}
	drawing, err := svg.Render(context.Background(), file, MaxSize)
	if err != nil {
		t.Fatal(err)
	}
	globe := straightAlpha(drawing)
	if *update {
		if err := os.WriteFile("default.png", asPNG(t, globe), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	stored := Default(MaxSize)
	for i := range globe.Pix {
		if d := int(globe.Pix[i]) - int(stored.Pix[i]); globe.Pix[i|3] > 0 && (d > 4 || d < -4) {
			t.Fatalf("default.png is not a drawing of default.svg; run: go test ./internal/image -run Default -update")
		}
	}
	for _, size := range []int{16, 32, 100} {
		if icon := Default(size); icon.Rect.Dx() != size || invisible(icon) {
			t.Errorf("default icon of %d pixels is %v", size, icon.Rect)
		}
	}
}

func TestEncode(t *testing.T) {
	icon := Default(64)
	for _, format := range []Kind{PNG, WebP, AVIF} {
		if format == AVIF && !HasAVIF {
			continue
		}
		t.Run(fmt.Sprint(format), func(t *testing.T) {
			file, err := Encode(context.Background(), icon, format)
			if err != nil {
				t.Fatal(err)
			}
			if kind := Detect(file); kind != format {
				t.Errorf("result has format %d", kind)
			}
			back := mustRender(t, file, 64)
			wantPixel(t, back, 0, 0, nothing)
			wantPixel(t, back, 32, 15, icon.NRGBAAt(32, 15))
			if format != AVIF && !bytes.Equal(visible(back), visible(icon)) {
				t.Error("pixels changed")
			}
		})
	}
}

// visible returns the pixels with all transparent ones made equal.
func visible(img *image.NRGBA) []byte {
	pix := bytes.Clone(img.Pix)
	for i := 0; i < len(pix); i += 4 {
		if pix[i+3] == 0 {
			copy(pix[i:], []byte{0, 0, 0, 0})
		}
	}
	return pix
}

func FuzzRender(f *testing.F) {
	small := filled(5, 3, red)
	f.Add(asPNG(f, small))
	f.Add(encoded(f, func(b *bytes.Buffer) error { return jpeg.Encode(b, small, nil) }))
	f.Add(encoded(f, func(b *bytes.Buffer) error { return gif.Encode(b, small, nil) }))
	f.Add(encoded(f, func(b *bytes.Buffer) error { return nativewebp.Encode(b, small, nil) }))
	f.Add(lossyWebP)
	f.Add(ico(dib(4, 32, red, true), dib(4, 8, red, true), asPNG(f, small)))
	f.Add(ico(dib(4, 1, red, true)))
	f.Add(bmp(dib(4, 24, red, false)))
	f.Add([]byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1miaf\x00\x00\x00\x10meta\x00\x00\x00\x00\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, file []byte) {
		if kind := Detect(file); kind == SVG || kind == AVIF {
			_, _, _ = avifSize(file) // the engines themselves are too slow for this
			return
		}
		icon, side, err := Render(context.Background(), file, 16)
		if (icon == nil) != (err != nil) || side < 0 {
			t.Errorf("icon %v, side %d, error %v", icon != nil, side, err)
		}
	})
}

func BenchmarkRender(b *testing.B) {
	photo := filled(512, 512, red)
	for i := range photo.Pix {
		if i%4 != 3 {
			photo.Pix[i] = uint8(i / 2048 * (i % 7))
		}
	}
	for name, file := range map[string][]byte{
		"ICO32": ico(dib(16, 32, red, true), dib(32, 32, red, true), dib(48, 32, red, true)),
		"PNG32": asPNG(b, filled(32, 32, red)), "PNG180": asPNG(b, filled(180, 180, red)), "PNG512": asPNG(b, photo),
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				mustRender(b, file, 32)
			}
		})
	}
}

func BenchmarkEncode(b *testing.B) {
	for _, size := range []int{32, 64, 256} {
		icon := Default(size)
		for name, format := range map[string]Kind{"PNG": PNG, "WebP": WebP, "AVIF": AVIF} {
			if format == AVIF && !HasAVIF {
				continue
			}
			b.Run(fmt.Sprint(name, size), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := Encode(context.Background(), icon, format); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
