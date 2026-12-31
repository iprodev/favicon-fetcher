//go:build !noavif

package image

import (
	"bytes"
	"context"
	"image"

	"github.com/gen2brain/avif"
)

// HasAVIF reports whether AVIF support is part of this build.
const HasAVIF = true

// avifQuality and avifSpeed were chosen on real icons: a lower speed takes three
// times as long and saves 2% of the bytes, a higher one costs 60% more bytes.
const (
	avifQuality = 75
	avifSpeed   = 8
)

func decodeAVIF(file []byte) (image.Image, error) {
	return avif.Decode(bytes.NewReader(file))
}

func encodeAVIF(ctx context.Context, w *bytes.Buffer, icon *image.NRGBA) error {
	// The encoder starts at 14 MB and grows with the picture.
	need := int64(14<<20 + 400*len(icon.Pix)/4)
	if err := memory.Acquire(ctx, need); err != nil {
		return err
	}
	defer memory.Release(need)
	return avif.Encode(w, icon, avif.Options{Quality: avifQuality, QualityAlpha: avifQuality, Speed: avifSpeed})
}
