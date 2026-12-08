package main

import (
	"bytes"
	"image"
	"image/jpeg"
	_ "image/png" // embedded covers are JPEG or PNG
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"

	"enginedj-eaas/library"
	"enginedj-eaas/store"
)

// artworkSize is the thumbnail bound Engine DJ uses for list artwork: large
// covers are scaled to fit 256x256 so a 25-track page stays far below the
// 4 MB message limit of the players' gRPC client.
const artworkSize = 256

// describe returns the track a file announces (tags and duration, read as
// a store import reads them: see store.ReadTrack) and its embedded artwork
// as a JPEG thumbnail (nil if none). A file that cannot be read keeps its
// file-name title.
func describe(path string) (library.Track, []byte) {
	t, picture, err := store.ReadTrack(path)
	if err != nil {
		base := filepath.Base(path)
		return library.Track{Title: strings.TrimSuffix(base, filepath.Ext(base)), Filename: base, Key: library.NoKey}, nil
	}
	t.Media = library.Media{} // the memory library announces its files itself
	return t, thumbnail(picture)
}

// maxArtworkPixels bounds the covers thumbnail decodes.
const maxArtworkPixels = 50_000_000

// thumbnail decodes a cover and re-encodes it as a JPEG no larger than
// artworkSize on its longer side; nil if it cannot be decoded.
func thumbnail(data []byte) []byte {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || int64(cfg.Width)*int64(cfg.Height) > maxArtworkPixels {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > artworkSize || h > artworkSize {
		if w >= h {
			w, h = artworkSize, max(1, h*artworkSize/w)
		} else {
			w, h = max(1, w*artworkSize/h), artworkSize
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 80}); err != nil {
		return nil
	}
	return out.Bytes()
}
