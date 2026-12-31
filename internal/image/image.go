// Package image turns icon files of any common format into square icons.
//
// Files come from any website, so nothing about them is trusted: the format is
// found from the content, sizes are checked before anything is decoded, and
// the decoders share a limited amount of memory.
package image

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"runtime"

	"golang.org/x/image/webp"
	"golang.org/x/sync/semaphore"

	"faviconsvc/internal/svg"
)

const (
	// MaxSize is the largest icon that is made.
	MaxSize = 256

	// maxSide is the longest side of a picture that is decoded.
	maxSide = 8192
	// maxMemory is what all pictures being decoded may use together. One that
	// needs more than this by itself is refused.
	maxMemory = 48 << 20
)

var (
	// ErrUnsupported means that the file is not a picture this package reads.
	ErrUnsupported = errors.New("image: unsupported format")
	// ErrTooLarge means that decoding the file would take too much memory.
	ErrTooLarge = errors.New("image: too large")
	// ErrBlank means that nothing would be visible.
	ErrBlank = errors.New("image: blank")
)

var (
	memory = semaphore.NewWeighted(maxMemory)
	cpus   = semaphore.NewWeighted(int64(runtime.GOMAXPROCS(0)))
)

// Picture is an icon that has been drawn.
type Picture = image.NRGBA

// Kind is the format of a file.
type Kind uint8

// The formats that icons come in.
const (
	Unknown Kind = iota
	PNG
	JPEG
	GIF
	WebP
	AVIF
	BMP
	ICO
	SVG

	iconBitmap // a picture inside an ICO file
)

// Type returns the media type of the formats that Encode writes.
func (k Kind) Type() string {
	switch k {
	case WebP:
		return "image/webp"
	case AVIF:
		return "image/avif"
	}
	return "image/png"
}

// Detect returns the format of a file, going by its content. Names and types
// are often wrong: many a favicon.ico is a PNG.
func Detect(file []byte) Kind {
	has := func(offset int, magic string) bool {
		return len(file) >= offset+len(magic) && string(file[offset:offset+len(magic)]) == magic
	}
	switch {
	case has(0, "\x89PNG\r\n\x1a\n"):
		return PNG
	case has(0, "\xff\xd8\xff"):
		return JPEG
	case has(0, "GIF87a"), has(0, "GIF89a"):
		return GIF
	case has(0, "RIFF") && has(8, "WEBP"):
		return WebP
	case has(4, "ftyp"):
		return AVIF
	case has(0, "\x00\x00\x01\x00"), has(0, "\x00\x00\x02\x00"):
		return ICO
	case has(0, "BM"):
		return BMP
	case svg.Is(file):
		return SVG
	}
	return Unknown
}

// Render draws an icon file on a transparent square with sides of size pixels.
// The picture is centered and keeps its shape. Natural is the longest side of
// the picture in the file, or 0 if it is a drawing that has no size of its own.
func Render(ctx context.Context, file []byte, size int) (icon *image.NRGBA, natural int, err error) {
	switch kind := Detect(file); kind {
	case SVG:
		icon, err = renderSVG(ctx, file, size)
		return icon, 0, err
	case ICO:
		err = ErrUnsupported
		for _, picture := range iconPictures(file, size) {
			icon, natural, err = render(ctx, picture.data, picture.kind, size)
			if err == nil || ctx.Err() != nil {
				break
			}
		}
		return icon, natural, err
	default:
		return render(ctx, file, kind, size)
	}
}

func renderSVG(ctx context.Context, file []byte, size int) (*image.NRGBA, error) {
	drawing, err := svg.Render(ctx, file, size)
	if err != nil {
		return nil, err
	}
	icon := straightAlpha(drawing)
	if nearlyBlank(icon) {
		return nil, ErrBlank
	}
	return icon, nil
}

func render(ctx context.Context, file []byte, kind Kind, size int) (icon *image.NRGBA, natural int, err error) {
	defer func() {
		// Not every decoder is made for hostile files.
		if p := recover(); p != nil {
			icon, natural, err = nil, 0, fmt.Errorf("%w: %v", ErrUnsupported, p)
		}
	}()
	need, err := memoryFor(file, kind)
	if err != nil {
		return nil, 0, err
	}
	if err = cpus.Acquire(ctx, 1); err != nil {
		return nil, 0, err
	}
	defer cpus.Release(1)
	if err = memory.Acquire(ctx, need); err != nil {
		return nil, 0, err
	}
	defer memory.Release(need)

	picture, err := decode(file, kind)
	if err != nil {
		return nil, 0, err
	}
	icon = fit(picture, size)
	if invisible(icon) {
		return nil, 0, ErrBlank
	}
	return icon, max(picture.Bounds().Dx(), picture.Bounds().Dy()), nil
}

func decode(file []byte, kind Kind) (image.Image, error) {
	r := bytes.NewReader(file)
	switch kind {
	case PNG:
		return png.Decode(r)
	case JPEG:
		return jpeg.Decode(r)
	case GIF:
		return gif.Decode(r)
	case WebP:
		return decodeWebP(r)
	case AVIF:
		return decodeAVIF(file)
	case BMP:
		return decodeBMP(file)
	case iconBitmap:
		return decodeDIB(file, 0, true)
	}
	return nil, ErrUnsupported
}

// memoryFor returns how much memory it takes to decode and scale a picture.
// It only reads the header.
func memoryFor(file []byte, kind Kind) (int64, error) {
	var width, height, perPixel int
	var config image.Config
	var err error
	r := bytes.NewReader(file)
	switch kind {
	case PNG:
		config, err = png.DecodeConfig(r)
		perPixel = bytesPerPixel(config.ColorModel)
		if len(file) > 28 && file[28] != 0 {
			perPixel *= 2 // interlaced: several pictures that are put together
		}
	case JPEG:
		config, err = jpeg.DecodeConfig(r)
		perPixel = 4
		if progressive(file) {
			perPixel = 16 // all coefficients are kept until the end
		}
	case GIF:
		config, err = gif.DecodeConfig(r)
		perPixel = bytesPerPixel(config.ColorModel)
	case WebP:
		width, height, err = webpSize(file)
		perPixel = 8
	case AVIF:
		width, height, err = avifSize(file)
		perPixel = 16
	case BMP:
		width, height, err = dibSize(file[min(bmpHeader, len(file)):], false)
		perPixel = 4
	case iconBitmap:
		width, height, err = dibSize(file, true)
		perPixel = 4
	default:
		err = ErrUnsupported
	}
	if err != nil {
		return 0, err
	}
	if config.Width != 0 {
		width, height = config.Width, config.Height
	}
	if width <= 0 || height <= 0 {
		return 0, ErrUnsupported
	}
	if width > maxSide || height > maxSide {
		return 0, ErrTooLarge
	}
	need := int64(width) * int64(height) * int64(perPixel)
	if need > maxMemory {
		return 0, ErrTooLarge
	}
	return need, nil
}

// bytesPerPixel counts the decoded picture and, for the models that cannot be
// scaled directly, a copy in RGBA.
func bytesPerPixel(model color.Model) int {
	switch model {
	case color.GrayModel:
		return 1
	case color.Gray16Model:
		return 6
	case color.RGBA64Model, color.NRGBA64Model:
		return 12
	}
	if _, ok := model.(color.Palette); ok {
		return 5
	}
	return 4
}

// progressive reports whether a JPEG is of the progressive kind.
func progressive(file []byte) bool {
	for i := 2; i+4 <= len(file) && file[i] == 0xff; {
		marker := file[i+1]
		if marker >= 0xc0 && marker <= 0xcf && marker != 0xc4 && marker != 0xc8 && marker != 0xcc {
			return marker == 0xc2
		}
		if marker == 0xff { // padding
			i++
			continue
		}
		i += 2 + int(binary.BigEndian.Uint16(file[i+2:]))
	}
	return true // unknown: expect the worst
}

// decodeWebP decodes a WebP picture. The library treats the colors of the lossy
// kind like those of a JPEG, which makes white light grey, so they are
// converted here.
func decodeWebP(r io.Reader) (image.Image, error) {
	img, err := webp.Decode(r)
	if err != nil {
		return nil, err
	}
	var yuv *image.YCbCr
	var alpha []byte
	var alphaStride int
	switch img := img.(type) {
	case *image.YCbCr:
		yuv = img
	case *image.NYCbCrA:
		yuv, alpha, alphaStride = &img.YCbCr, img.A, img.AStride
	default:
		return img, nil
	}

	channel := func(v int32) uint8 { return uint8(min(max(v>>8, 0), 255)) }
	b := yuv.Rect
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := range b.Dy() {
		out := dst.Pix[y*dst.Stride:][:4*b.Dx()]
		for x := range b.Dx() {
			ci := yuv.COffset(b.Min.X+x, b.Min.Y+y)
			light := 298*(int32(yuv.Y[yuv.YOffset(b.Min.X+x, b.Min.Y+y)])-16) + 128
			cb, cr := int32(yuv.Cb[ci])-128, int32(yuv.Cr[ci])-128
			p := out[4*x:][:4]
			p[0] = channel(light + 409*cr)
			p[1] = channel(light - 100*cb - 208*cr)
			p[2] = channel(light + 516*cb)
			p[3] = 255
			if alpha != nil {
				p[3] = alpha[y*alphaStride+x]
			}
		}
	}
	return dst, nil
}

// webpSize returns the size of the bitmap in a WebP file. The size in the
// header of the extended format is only a claim.
func webpSize(file []byte) (width, height int, err error) {
	for b := file[12:]; len(b) >= 8; {
		size := int(binary.LittleEndian.Uint32(b[4:]))
		data := b[8:]
		switch {
		case string(b[:4]) == "VP8 " && len(data) >= 10:
			return int(binary.LittleEndian.Uint16(data[6:]) & 0x3fff), int(binary.LittleEndian.Uint16(data[8:]) & 0x3fff), nil
		case string(b[:4]) == "VP8L" && len(data) >= 5:
			bits := binary.LittleEndian.Uint32(data[1:])
			return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1, nil
		}
		size += size & 1
		if size > len(data) {
			break
		}
		b = data[size:]
	}
	return 0, 0, ErrUnsupported
}
