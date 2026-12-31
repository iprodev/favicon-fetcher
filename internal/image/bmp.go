package image

import (
	"cmp"
	"encoding/binary"
	"image"
	"image/color"
	"slices"
)

// ICO files hold the same icon in several sizes, each a PNG or a bitmap as in
// BMP files. The bitmaps are decoded here because real icons break the rules in
// ways that browsers accept: no mask, a wrong size, an alpha channel that is
// all zero.

const (
	icoHeader = 6
	icoEntry  = 16
	bmpHeader = 14
	dibHeader = 40
)

type iconPicture struct {
	kind Kind
	data []byte
	side int
	// depth ranks the colors: 0 for up to 16, 1 for up to 256, 2 for more and
	// 3 if there are smooth edges as well.
	depth int
}

// iconPictures returns the pictures in an ICO file, the best one for size first.
func iconPictures(file []byte, size int) []iconPicture {
	if len(file) < icoHeader {
		return nil
	}
	var list []iconPicture
	count := int(binary.LittleEndian.Uint16(file[4:]))
	for i := range min(count, 100) {
		at := icoHeader + i*icoEntry
		if at+icoEntry > len(file) {
			break
		}
		length := uint64(binary.LittleEndian.Uint32(file[at+8:]))
		offset := uint64(binary.LittleEndian.Uint32(file[at+12:]))
		if offset >= uint64(len(file)) {
			continue
		}
		p := iconPicture{kind: iconBitmap, data: file[offset:min(offset+length, uint64(len(file)))], depth: 3}
		if Detect(p.data) == PNG && len(p.data) >= 24 {
			p.kind = PNG
			p.side = int(max(binary.BigEndian.Uint32(p.data[16:]), binary.BigEndian.Uint32(p.data[20:])))
		} else {
			width, height, err := dibSize(p.data, true)
			if err != nil {
				continue
			}
			p.side = max(width, height)
			switch bits := binary.LittleEndian.Uint16(p.data[14:]); {
			case bits <= 4:
				p.depth = 0
			case bits == 8:
				p.depth = 1
			case bits < 32:
				p.depth = 2
			}
		}
		list = append(list, p)
	}

	// Large enough comes first, then more colors, then the least scaling.
	slices.SortStableFunc(list, func(a, b iconPicture) int {
		aFits, bFits := a.side >= size, b.side >= size
		if aFits != bFits {
			return cmp.Compare(b.side, a.side)
		}
		bySide := cmp.Compare(a.side, b.side)
		if !aFits {
			return cmp.Or(-bySide, cmp.Compare(b.depth, a.depth), cmp.Compare(a.kind, b.kind))
		}
		return cmp.Or(cmp.Compare(b.depth, a.depth), bySide, cmp.Compare(a.kind, b.kind))
	})
	return list
}

// decodeBMP decodes a BMP file.
func decodeBMP(file []byte) (image.Image, error) {
	if len(file) < bmpHeader+dibHeader {
		return nil, ErrUnsupported
	}
	pixels := int64(binary.LittleEndian.Uint32(file[10:])) - bmpHeader
	if pixels < dibHeader || pixels > int64(len(file)) {
		return nil, ErrUnsupported
	}
	return decodeDIB(file[bmpHeader:], int(pixels), false)
}

// dibSize returns the size of a bitmap. In an icon the height counts the
// bitmap and its mask.
func dibSize(b []byte, icon bool) (width, height int, err error) {
	if len(b) < dibHeader || binary.LittleEndian.Uint32(b) < dibHeader {
		return 0, 0, ErrUnsupported
	}
	width = int(int32(binary.LittleEndian.Uint32(b[4:])))
	height = int(int32(binary.LittleEndian.Uint32(b[8:])))
	if height < 0 {
		height = -height
	}
	if icon {
		height /= 2
	}
	if width <= 0 || height <= 0 {
		return 0, 0, ErrUnsupported
	}
	return width, height, nil
}

// decodeDIB decodes a bitmap. Pixels is where its pixels start, or 0 if they
// follow the header and the palette.
func decodeDIB(b []byte, pixels int, icon bool) (image.Image, error) {
	width, height, err := dibSize(b, icon)
	if err != nil {
		return nil, err
	}
	header := int64(binary.LittleEndian.Uint32(b))
	topDown := int32(binary.LittleEndian.Uint32(b[8:])) < 0
	bits := int(binary.LittleEndian.Uint16(b[14:]))
	compression := binary.LittleEndian.Uint32(b[16:])
	colors := int64(binary.LittleEndian.Uint32(b[32:]))

	const plain, bitFields = 0, 3
	if compression == bitFields && bits == 32 {
		// Only the usual order of channels is supported, which is the plain one.
		if len(b) < dibHeader+12 || binary.LittleEndian.Uint32(b[40:]) != 0xff0000 || binary.LittleEndian.Uint32(b[48:]) != 0xff {
			return nil, ErrUnsupported
		}
		if header == dibHeader {
			header += 12
		}
	} else if compression != plain {
		return nil, ErrUnsupported
	}

	var palette []color.NRGBA
	switch bits {
	case 1, 4, 8:
		if colors <= 0 || colors > 1<<bits {
			colors = 1 << bits
		}
		if header+4*colors > int64(len(b)) {
			return nil, ErrUnsupported
		}
		palette = make([]color.NRGBA, 1<<bits)
		for i := range colors {
			c := b[header+4*i:]
			palette[i] = color.NRGBA{c[2], c[1], c[0], 255}
		}
		header += 4 * colors
	case 16, 24, 32:
	default:
		return nil, ErrUnsupported
	}
	if pixels == 0 {
		pixels = int(min(header, int64(len(b))))
	}

	// Rows are padded to four bytes and usually stored bottom first.
	stride := (width*bits + 31) / 32 * 4
	data := b[pixels:]
	if len(data) < stride*height {
		return nil, ErrUnsupported
	}
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	row := func(y int) []byte {
		if !topDown {
			y = height - 1 - y
		}
		return img.Pix[y*img.Stride:][:4*width]
	}
	var alpha byte
	for y := range height {
		in, out := data[y*stride:][:stride], row(y)
		switch bits {
		case 32:
			for x := 0; x < len(out); x += 4 {
				out[x], out[x+1], out[x+2], out[x+3] = in[x+2], in[x+1], in[x], in[x+3]
				alpha |= in[x+3]
			}
		case 24:
			for x := range width {
				out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = in[3*x+2], in[3*x+1], in[3*x], 255
			}
		case 16:
			for x := range width {
				v := binary.LittleEndian.Uint16(in[2*x:])
				for c, shift := range []int{10, 5, 0} {
					five := byte(v >> shift & 31)
					out[4*x+c] = five<<3 | five>>2
				}
				out[4*x+3] = 255
			}
		default:
			for x := range width {
				at := x * bits
				c := palette[in[at/8]>>(8-bits-at%8)&(1<<bits-1)]
				out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = c.R, c.G, c.B, c.A
			}
		}
	}
	if alpha != 0 {
		return img, nil // the alpha channel says it all
	}
	if bits == 32 {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	if !icon {
		return img, nil
	}

	// One bit for each pixel says whether it is transparent.
	mask := data[stride*height:]
	stride = (width + 31) / 32 * 4
	if len(mask) < stride*height {
		return img, nil
	}
	for y := range height {
		in, out := mask[y*stride:], row(y)
		for x := range width {
			if in[x/8]>>(7-x%8)&1 != 0 {
				clear(out[4*x:][:4])
			}
		}
	}
	return img, nil
}
