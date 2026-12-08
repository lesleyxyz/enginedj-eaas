package synth

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
)

// WriteMedia creates the audio files of the synthetic library under root (the
// "Engine Library" folder). The bytes depend only on the track ids, so a test
// recreates exactly the files Engine DJ served.
func WriteMedia(root string, lib *Library) error {
	for _, t := range lib.Tracks {
		if t.File == "" {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(t.File))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		var data []byte
		if !t.emptyFile() {
			data = WAV(t.ID, t.Samples)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// WAV returns a mono 16-bit 44.1 kHz PCM file of n samples: a triangle wave
// whose period depends on seed, computed with integer arithmetic only.
func WAV(seed int64, n int) []byte {
	const rate, channels, bits = 44100, 1, 16
	dataLen := n * channels * bits / 8
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+dataLen))
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(1)) // PCM
	binary.Write(&b, binary.LittleEndian, uint16(channels))
	binary.Write(&b, binary.LittleEndian, uint32(rate))
	binary.Write(&b, binary.LittleEndian, uint32(rate*channels*bits/8))
	binary.Write(&b, binary.LittleEndian, uint16(channels*bits/8))
	binary.Write(&b, binary.LittleEndian, uint16(bits))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(dataLen))
	period := int(50 + seed%50)
	for i := 0; i < n; i++ {
		phase := i % period
		v := phase * 4 * 8000 / period
		if phase >= period/2 {
			v = 2*16000 - v
		}
		binary.Write(&b, binary.LittleEndian, int16(v-8000))
	}
	return b.Bytes()
}

func solid(w, h int, r, g, b uint8) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{r, g, b, 255})
		}
	}
	return img
}

func pngImage(w, h int, r, g, b uint8) []byte {
	var buf bytes.Buffer
	png.Encode(&buf, solid(w, h, r, g, b))
	return buf.Bytes()
}

func jpegImage(w, h int, r, g, b uint8) []byte {
	var buf bytes.Buffer
	jpeg.Encode(&buf, solid(w, h, r, g, b), &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

// WriteStores creates the files Engine DJ keeps outside m.db: artwork
// ("Engine Library/Artwork/<base64url(sha1)>.jpg") and RGB overviews
// ("Database2/OverviewData/<uuid>/<track id>.rgb"). uuid is the library's
// Information.uuid.
func WriteStores(root, uuid string, lib *Library) error {
	art := filepath.Join(root, "Artwork")
	if err := os.MkdirAll(art, 0o755); err != nil {
		return err
	}
	for name, data := range lib.ArtFiles {
		if err := os.WriteFile(filepath.Join(art, name), data, 0o644); err != nil {
			return err
		}
	}
	rgb := filepath.Join(root, "Database2", "OverviewData", uuid)
	if err := os.MkdirAll(rgb, 0o755); err != nil {
		return err
	}
	for id, data := range lib.RGB {
		if err := os.WriteFile(filepath.Join(rgb, itoa(id)+".rgb"), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
