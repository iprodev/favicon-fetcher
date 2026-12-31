//go:build noavif

package image

import (
	"bytes"
	"context"
	"image"
)

// HasAVIF reports whether AVIF support is part of this build.
const HasAVIF = false

func decodeAVIF([]byte) (image.Image, error) { return nil, ErrUnsupported }

func encodeAVIF(context.Context, *bytes.Buffer, *image.NRGBA) error { return ErrUnsupported }
