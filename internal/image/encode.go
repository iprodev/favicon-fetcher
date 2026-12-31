package image

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"sync"

	"github.com/HugoSmits86/nativewebp"
)

// Encode writes an icon in the given format: PNG, WebP or AVIF.
func Encode(ctx context.Context, icon *image.NRGBA, format Kind) ([]byte, error) {
	if err := cpus.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer cpus.Release(1)

	var b bytes.Buffer
	var err error
	switch format {
	case AVIF:
		err = encodeAVIF(ctx, &b, icon)
	case WebP:
		err = nativewebp.Encode(&b, icon, nil)
	default:
		encoder := png.Encoder{BufferPool: pngBuffers{}}
		err = encoder.Encode(&b, icon)
	}
	if err != nil {
		return nil, err
	}
	return bytes.Clone(b.Bytes()), nil
}

// pngBuffers lets the encoder reuse its buffers, which are 1 MB each time.
type pngBuffers struct{}

var pngPool sync.Pool

func (pngBuffers) Get() *png.EncoderBuffer {
	b, _ := pngPool.Get().(*png.EncoderBuffer)
	return b
}

func (pngBuffers) Put(b *png.EncoderBuffer) { pngPool.Put(b) }
