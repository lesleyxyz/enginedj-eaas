package main

import (
	"bytes"
	"hash/fnv"
	"image"
	"image/color"
	"image/jpeg"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// cover draws a 128x128 JPEG: a colour derived from tint and up to three
// short text lines in large pixel letters.
func cover(tint string, lines ...string) []byte {
	const small = 48 // drawn at 48x48, scaled up for a pixel-art look
	h := fnv.New32a()
	h.Write([]byte(tint))
	sum := h.Sum32()
	bg := color.RGBA{uint8(40 + sum%160), uint8(40 + sum/160%160), uint8(40 + sum/25600%160), 255}
	img := image.NewRGBA(image.Rect(0, 0, small, small))
	draw.Draw(img, img.Bounds(), &image.Uniform{bg}, image.Point{}, draw.Src)
	for y := 0; y < small; y++ { // darker lower half
		for x := 0; x < small; x++ {
			if y > small/2 {
				c := img.RGBAAt(x, y)
				img.SetRGBA(x, y, color.RGBA{c.R * 3 / 4, c.G * 3 / 4, c.B * 3 / 4, 255})
			}
		}
	}
	d := font.Drawer{Dst: img, Src: image.White, Face: basicfont.Face7x13}
	for i, line := range lines[:min(len(lines), 3)] {
		if len(line) > 6 {
			line = line[:6]
		}
		w := d.MeasureString(line).Ceil()
		d.Dot = fixed.P((small-w)/2, 12+i*14)
		d.DrawString(line)
	}
	big := image.NewRGBA(image.Rect(0, 0, 128, 128))
	draw.NearestNeighbor.Scale(big, big.Bounds(), img, img.Bounds(), draw.Src, nil)
	var out bytes.Buffer
	jpeg.Encode(&out, big, &jpeg.Options{Quality: 85})
	return out.Bytes()
}
