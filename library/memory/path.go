package memory

import (
	"path/filepath"
	"strings"
)

// absolute returns file as an absolute path with forward slashes, the form
// Engine DJ announces in TrackBlobUrl ("C:/Users/…/track.mp3").
func absolute(file string) (string, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(abs, `\`, "/"), nil
}
