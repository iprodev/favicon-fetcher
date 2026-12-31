package main

import (
	"os"
	"path/filepath"
	"testing"

	"faviconsvc/internal/image"
)

func TestConvert(t *testing.T) {
	path := filepath.Join(t.TempDir(), "favicon.ico")
	if err := os.WriteFile(path, image.DefaultPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := convert(path, 48); err != nil {
		t.Fatal(err)
	}
	if file, err := os.ReadFile(path + ".test.png"); err != nil || image.Detect(file) != image.PNG {
		t.Errorf("no PNG file: %v", err)
	}
	if err := os.WriteFile(path, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if convert(path, 48) == nil || convert(path+"x", 48) == nil {
		t.Error("no error for a file that is not an icon or not there")
	}
}
