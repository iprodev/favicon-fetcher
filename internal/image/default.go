package image

import (
	"bytes"
	_ "embed"
	"image"
	"image/png"
)

// DefaultPNG is default.svg drawn at the largest size. It is stored as a
// picture so that the default icon does not depend on anything that can fail.
//
//go:embed default.png
var DefaultPNG []byte

// Default returns the globe that stands in for a missing icon.
func Default(size int) *image.NRGBA {
	globe, err := png.Decode(bytes.NewReader(DefaultPNG))
	if err != nil {
		panic(err) // the file is part of the program
	}
	return fit(globe, size)
}
