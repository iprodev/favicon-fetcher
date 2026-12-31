package image

import (
	"image"
	"image/draw"

	xdraw "golang.org/x/image/draw"
)

// fit scales a picture into a transparent square, centered and in its own shape.
func fit(src image.Image, size int) *image.NRGBA {
	b := src.Bounds()
	if n := blockSize(b.Dx(), b.Dy(), size); n > 1 {
		src = shrink(src, n)
	} else {
		src = scalable(src)
	}
	b = src.Bounds()
	if b.Dx() == size && b.Dy() == size {
		switch src := src.(type) {
		case *image.NRGBA:
			return src
		case *image.RGBA:
			return straightAlpha(src)
		}
	}

	longest := max(b.Dx(), b.Dy())
	width := max(1, (b.Dx()*size+longest/2)/longest)
	height := max(1, (b.Dy()*size+longest/2)/longest)
	at := image.Pt((size-width)/2, (size-height)/2)
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	xdraw.CatmullRom.Scale(dst, image.Rectangle{Min: at, Max: at.Add(image.Pt(width, height))}, src, b, draw.Src, nil)
	return straightAlpha(dst)
}

// scalable returns src in one of the types that are scaled quickly.
func scalable(src image.Image) image.Image {
	switch src.(type) {
	case *image.NRGBA, *image.RGBA, *image.YCbCr, *image.Gray:
		return src
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Rect, src, b.Min, draw.Src)
	return dst
}

// blockSize returns the size of the blocks that shrink should use for a picture
// of the given size, or 1 if it is not needed.
func blockSize(width, height, size int) int {
	longest := max(width, height)
	for n := longest / (3 * size); n > 1 && n >= longest/(8*size); n-- {
		if width%n == 0 && height%n == 0 {
			return n
		}
	}
	// Blocks that do not fill the last row move edges a little. That only
	// goes unnoticed in a picture that is much too large.
	if longest > 12*size {
		return longest / (4 * size)
	}
	return 1
}

// shrink averages blocks of n by n pixels. A picture that is much larger than
// the icon goes through this first. The result looks the same as scaling at
// once, but it is several times faster and needs little memory.
func shrink(src image.Image, n int) *image.RGBA {
	b := src.Bounds()
	width, height := (b.Dx()+n-1)/n, (b.Dy()+n-1)/n
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	row := image.NewRGBA(image.Rect(0, 0, b.Dx(), 1))
	sums := make([]uint32, 4*width)
	for y := range height {
		clear(sums)
		rows := min(n, b.Dy()-y*n)
		for i := range rows {
			draw.Draw(row, row.Rect, src, image.Pt(b.Min.X, b.Min.Y+y*n+i), draw.Src)
			pix := row.Pix
			for x := 0; x < len(sums); x += 4 {
				sum := sums[x : x+4 : x+4]
				block := pix[:min(4*n, len(pix))]
				pix = pix[len(block):]
				for ; len(block) >= 4; block = block[4:] {
					sum[0] += uint32(block[0])
					sum[1] += uint32(block[1])
					sum[2] += uint32(block[2])
					sum[3] += uint32(block[3])
				}
			}
		}
		out := dst.Pix[y*dst.Stride:]
		for i, sum := range sums {
			count := uint32(rows * min(n, b.Dx()-i/4*n))
			out[i] = uint8((sum + count/2) / count)
		}
	}
	return dst
}

// straightAlpha converts a picture whose colors are multiplied by their alpha,
// as drawing needs, to one whose colors are not, as files need. It reuses the
// pixels.
func straightAlpha(img *image.RGBA) *image.NRGBA {
	pix := img.Pix
	for i := 0; i+4 <= len(pix); i += 4 {
		p := pix[i : i+4 : i+4]
		if a := uint32(p[3]); a != 0 && a != 255 {
			p[0] = uint8(min(255, (uint32(p[0])*255+a/2)/a))
			p[1] = uint8(min(255, (uint32(p[1])*255+a/2)/a))
			p[2] = uint8(min(255, (uint32(p[2])*255+a/2)/a))
		}
	}
	return &image.NRGBA{Pix: pix, Stride: img.Stride, Rect: img.Rect}
}

// invisible reports whether every pixel is transparent or almost.
func invisible(img *image.NRGBA) bool {
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] > 8 {
			return false
		}
	}
	return true
}

// nearlyBlank reports whether an icon would not show on a white page.
func nearlyBlank(img *image.NRGBA) bool {
	seen := 0
	for i := 0; i+4 <= len(img.Pix); i += 4 {
		p := img.Pix[i : i+4 : i+4]
		if p[3] >= 128 && min(p[0], p[1], p[2]) <= 250 {
			if seen++; seen > len(img.Pix)/4/256 {
				return false
			}
		}
	}
	return true
}
