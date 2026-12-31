package image

import (
	"encoding/binary"
)

// avifSize returns the size of the largest picture in an AVIF file.
//
// The size that the file states is not enough. The compressed data inside has
// its own, and that is what the decoder reserves memory for: a file of a few
// hundred bytes can say 32x32 outside and 16384x16384 inside.
//
// Only a plain picture is accepted. Animations and pictures put together from
// tiles are refused.
func avifSize(file []byte) (width, height int, err error) {
	var meta []byte
	plain := false
	boxes(file, func(kind string, data []byte) {
		switch kind {
		case "ftyp":
			plain = len(data) >= 4 && string(data[:4]) != "avis"
		case "moov":
			plain = false
		case "meta":
			if len(data) > 4 && meta == nil {
				meta = data[4:]
			}
		}
	})
	if !plain || meta == nil {
		return 0, 0, ErrUnsupported
	}

	var iloc, idat []byte
	pictures := map[uint32]bool{} // items that hold AV1 data
	boxes(meta, func(kind string, data []byte) {
		switch kind {
		case "iloc":
			iloc = data
		case "idat":
			idat = data
		case "iinf":
			if len(data) < 6 {
				return
			}
			entries := data[6:]
			if data[0] != 0 {
				entries = data[min(8, len(data)):]
			}
			boxes(entries, func(kind string, data []byte) {
				r := fields{b: data}
				version, _ := r.uint(1), r.uint(3)
				idSize := 2
				if version == 3 {
					idSize = 4
				}
				id, _ := r.uint(idSize), r.uint(2)
				if kind == "infe" && version >= 2 && len(r.b) >= 4 && string(r.b[:4]) == "av01" {
					pictures[id] = true
				}
			})
		case "iprp":
			boxes(data, func(kind string, data []byte) {
				if kind != "ipco" {
					return
				}
				boxes(data, func(kind string, data []byte) {
					if kind == "ispe" && len(data) >= 12 {
						width = max(width, int(binary.BigEndian.Uint32(data[4:])))
						height = max(height, int(binary.BigEndian.Uint32(data[8:])))
					}
				})
			})
		}
	})

	// Find the data of each picture and read the size in it.
	r := fields{b: iloc}
	version := r.uint(1)
	r.uint(3)
	sizes := r.uint(2)
	offsetSize, lengthSize := int(sizes>>12), int(sizes>>8&15)
	baseSize, indexSize := int(sizes>>4&15), int(sizes&15)
	if version == 0 {
		indexSize = 0
	}
	idSize := 2
	if version >= 2 {
		idSize = 4
	}
	found := 0
	for range min(r.uint(idSize), 256) {
		id := r.uint(idSize)
		source := file
		if version > 0 {
			switch r.uint(2) & 15 {
			case 0:
			case 1:
				source = idat
			default:
				return 0, 0, ErrUnsupported
			}
		}
		r.uint(2)
		base := r.uint64(baseSize)
		extents := r.uint(2)
		for range extents {
			r.uint64(indexSize)
			start := base + r.uint64(offsetSize)
			length := r.uint64(lengthSize)
			if r.failed {
				return 0, 0, ErrUnsupported
			}
			if !pictures[id] {
				continue
			}
			if extents > 1 || start >= uint64(len(source)) {
				return 0, 0, ErrUnsupported
			}
			w, h, ok := av1Size(source[start:min(start+length, uint64(len(source)))])
			if !ok {
				return 0, 0, ErrUnsupported
			}
			width, height = max(width, w), max(height, h)
			found++
		}
	}
	if found == 0 || found < len(pictures) {
		return 0, 0, ErrUnsupported
	}
	return width, height, nil
}

// boxes calls f for each box in b, the building block of this kind of file.
func boxes(b []byte, f func(kind string, data []byte)) {
	for len(b) >= 8 {
		size, header := uint64(binary.BigEndian.Uint32(b)), uint64(8)
		if size == 1 && len(b) >= 16 {
			size, header = binary.BigEndian.Uint64(b[8:]), 16
		} else if size == 0 {
			size = uint64(len(b))
		}
		if size < header || size > uint64(len(b)) {
			return
		}
		f(string(b[4:8]), b[header:size])
		b = b[size:]
	}
}

// fields reads big-endian numbers. After reading past the end it returns zeros.
type fields struct {
	b      []byte
	failed bool
}

func (r *fields) uint64(size int) (v uint64) {
	if size > len(r.b) || size > 8 {
		r.b, r.failed = nil, true
		return 0
	}
	for _, c := range r.b[:size] {
		v = v<<8 | uint64(c)
	}
	r.b = r.b[size:]
	return v
}

func (r *fields) uint(size int) uint32 { return uint32(r.uint64(size)) }

// av1Size returns the largest picture that AV1 data can contain, from its
// sequence headers.
func av1Size(b []byte) (width, height int, ok bool) {
	for len(b) >= 2 {
		kind, extended, sized := b[0]>>3&15, b[0]&4 != 0, b[0]&2 != 0
		b = b[1:]
		if extended {
			b = b[1:]
		}
		size := len(b)
		if sized {
			v, n := binary.Uvarint(b)
			if n <= 0 || v > uint64(len(b)-n) {
				return 0, 0, false
			}
			b, size = b[n:], int(v)
		}
		if kind == 1 {
			w, h, valid := sequenceSize(b[:size])
			if !valid {
				return 0, 0, false
			}
			width, height, ok = max(width, w), max(height, h), true
		}
		b = b[size:]
	}
	return width, height, ok
}

// sequenceSize reads a sequence header as far as the picture size. The names
// are those of section 5.5 of the AV1 specification.
func sequenceSize(b []byte) (width, height int, ok bool) {
	r := bitReader{b: b}
	r.read(3) // seq_profile
	r.read(1) // still_picture
	if reduced := r.read(1) == 1; reduced {
		r.read(5) // seq_level_idx
	} else {
		modelInfo, delayLength := false, 0
		if r.read(1) == 1 { // timing_info_present_flag
			r.read(32)
			r.read(32)
			if r.read(1) == 1 { // equal_picture_interval
				zeros := 0
				for r.read(1) == 0 && !r.failed && zeros < 32 {
					zeros++
				}
				r.read(zeros)
			}
			if modelInfo = r.read(1) == 1; modelInfo {
				delayLength = int(r.read(5)) + 1
				r.read(32)
				r.read(10)
			}
		}
		displayDelay := r.read(1) == 1
		for range r.read(5) + 1 { // operating_points_cnt_minus_1
			r.read(12)
			if r.read(5) > 7 {
				r.read(1)
			}
			if modelInfo && r.read(1) == 1 {
				r.read(delayLength)
				r.read(delayLength)
				r.read(1)
			}
			if displayDelay && r.read(1) == 1 {
				r.read(4)
			}
		}
	}
	// A frame may differ from the size that follows here, but it cannot be
	// larger than these numbers of bits can say.
	width, height = 2<<r.read(4), 2<<r.read(4)
	return width, height, !r.failed
}

type bitReader struct {
	b      []byte
	at     int // in bits
	failed bool
}

func (r *bitReader) read(n int) (v uint32) {
	if r.at+n > len(r.b)*8 {
		r.failed = true
		return 0
	}
	for n > 0 {
		left := 8 - r.at%8
		take := min(left, n)
		v = v<<take | uint32(r.b[r.at/8]>>(left-take))&(1<<take-1)
		r.at += take
		n -= take
	}
	return v
}
