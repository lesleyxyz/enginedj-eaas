package store

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png" // decoder for embedded pictures
	"strconv"

	"enginedj-eaas/library"

	"golang.org/x/image/draw"
)

// Preview artwork is stored the way Engine DJ 5.1.0 stores pictures of new
// imports (re/findings/14-external-blob-stores.md §3c): keyed by the SHA-1
// of the picture as embedded in the file, re-encoded as JPEG quality 25,
// and scaled to fit inside 256x256 (aspect ratio kept) only when both sides
// exceed 256.
const (
	artworkSize    = 256
	artworkQuality = 25
	// maxArtworkPixels bounds the pictures Import decodes.
	maxArtworkPixels = 50_000_000
)

// picture is an embedded picture prepared for storage.
type picture struct {
	hash   [sha1.Size]byte // of the embedded bytes
	source []byte
	jpeg   []byte // nil when the hash was already stored
}

// preparePicture hashes an embedded picture and, unless the library
// already holds it, renders its thumbnail. Decoding happens outside any
// transaction.
func (s *Store) preparePicture(ctx context.Context, data []byte) (*picture, error) {
	if len(data) == 0 {
		return nil, nil
	}
	p := &picture{hash: sha1.Sum(data), source: data}
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM artwork WHERE hash = ?)`, p.hash[:]).Scan(&exists)
	if err != nil || exists {
		return p, err
	}
	if p.jpeg, err = thumbnail(data); err != nil {
		return nil, err
	}
	return p, nil
}

// thumbnail decodes a JPEG or PNG picture and renders Engine DJ's preview:
// fitted inside artworkSize x artworkSize when both sides exceed it,
// saved as JPEG at artworkQuality.
func thumbnail(data []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("store: artwork: %w", err)
	}
	if format != "jpeg" && format != "png" {
		return nil, fmt.Errorf("store: artwork: unsupported %s picture", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxArtworkPixels {
		return nil, fmt.Errorf("store: artwork: unsupported size %dx%d", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("store: artwork: %w", err)
	}
	img := src
	if b := src.Bounds(); b.Dx() > artworkSize && b.Dy() > artworkSize {
		w, h := fitInside(b.Dx(), b.Dy(), artworkSize)
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
		img = dst
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: artworkQuality}); err != nil {
		return nil, fmt.Errorf("store: artwork: %w", err)
	}
	return out.Bytes(), nil
}

// fitInside is Qt's QImage::scaled(n, n, Qt::KeepAspectRatio) size: the
// largest size with the aspect ratio of w x h (rounded down) that fits
// inside n x n, at least 1x1.
func fitInside(w, h, n int) (int, int) {
	if rw := int64(n) * int64(w) / int64(h); rw <= int64(n) {
		return max(1, int(rw)), n
	}
	return n, max(1, int(int64(n)*int64(h)/int64(w)))
}

// storePicture returns the artwork row for p (NULL for nil), inserting it
// when it is new.
func storePicture(ctx context.Context, tx *sql.Tx, p *picture) (sql.NullInt64, error) {
	var id sql.NullInt64
	if p == nil {
		return id, nil
	}
	err := tx.QueryRowContext(ctx, `SELECT id FROM artwork WHERE hash = ?`, p.hash[:]).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	data := p.jpeg
	if data == nil { // stored when prepared, collected since
		if data, err = thumbnail(p.source); err != nil {
			return sql.NullInt64{}, nil
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO artwork (hash, jpeg) VALUES (?, ?)`, p.hash[:], data)
	if err != nil {
		return id, err
	}
	id.Int64, err = res.LastInsertId()
	id.Valid = err == nil
	return id, err
}

// dropArtwork deletes a picture unless a track still uses it.
func dropArtwork(ctx context.Context, tx *sql.Tx, id int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM artwork WHERE id = ?1 AND NOT EXISTS (SELECT 1 FROM track WHERE artwork_id = ?1)`, id)
	return err
}

// collectArtwork deletes artwork no track refers to any more.
func collectArtwork(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM artwork WHERE id NOT IN (SELECT artwork_id FROM track WHERE artwork_id IS NOT NULL)`)
	return err
}

// Artwork returns the JPEG preview artwork of a track (Track.ArtworkID).
func (s *Store) Artwork(ctx context.Context, artworkID string) ([]byte, error) {
	id, err := strconv.ParseInt(artworkID, 10, 64)
	if err != nil {
		return nil, library.ErrNotFound
	}
	var data []byte
	err = s.db.QueryRowContext(ctx, `SELECT jpeg FROM artwork WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	return data, err
}
