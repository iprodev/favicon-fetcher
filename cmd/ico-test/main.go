// A small tool that shows what the server makes of an icon file.
//
// Usage: go run ./cmd/ico-test -file path/to/favicon.ico [-size 32]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"faviconsvc/internal/image"
)

func main() {
	path := flag.String("file", "", "icon file to test (ICO, PNG, SVG, ...)")
	size := flag.Int("size", 32, "size of the result")
	flag.Parse()
	if *path == "" || *size < 1 || *size > image.MaxSize {
		flag.Usage()
		os.Exit(2)
	}
	if err := convert(*path, *size); err != nil {
		fmt.Fprintf(os.Stderr, "❌ %s: %v\n", *path, err)
		os.Exit(1)
	}
}

func convert(path string, size int) error {
	file, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	ctx := context.Background()
	icon, natural, err := image.Render(ctx, file, size)
	if err != nil {
		return err
	}
	if natural == 0 {
		fmt.Printf("✅ %s: a drawing for any size\n", path)
	} else {
		fmt.Printf("✅ %s: the best picture for this size has %d pixels\n", path, natural)
	}
	png, err := image.Encode(ctx, icon, image.PNG)
	if err != nil {
		return err
	}
	out := path + ".test.png"
	if err := os.WriteFile(out, png, 0o644); err != nil {
		return err
	}
	fmt.Printf("💾 %s: %dx%d, %d bytes\n", out, size, size, len(png))
	return nil
}
