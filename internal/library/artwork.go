package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"

	"github.com/cockroachdb/errors"
	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	large     = 240
	maxPixels = 100_000_000
	quality   = 90
	small     = 80
)

// ! artwork gives each different picture a name that follows from what it shows, so it stays where it is
// ! when others come and go.
func (l *loader) artwork(ctx context.Context) error {
	rows, err := l.db.QueryContext(ctx, `SELECT track_uuid, file_index, coalesce(sha256, ''), length(data) FROM artwork_files WHERE length(data) > 0 ORDER BY track_uuid, file_index`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type picture struct {
		index int64
		sha   string
		size  int64
		track string
	}
	var pictures []picture
	for rows.Next() {
		var p picture
		if err := rows.Scan(&p.track, &p.index, &p.sha, &p.size); err != nil {
			return err
		}
		if len(pictures) == 0 || pictures[len(pictures)-1].track != p.track {
			pictures = append(pictures, p)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	named, taken := map[string]string{}, map[uint32]bool{}
	for _, p := range pictures {
		if p.sha == "" {
			data, err := l.picture(ctx, p.track, p.index)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			p.sha = hex.EncodeToString(sum[:])
		}
		if named[p.sha] == "" {
			sum := sha256.Sum256([]byte(p.sha))
			n := binary.BigEndian.Uint32(sum[:]) % coverNumbers
			for taken[n] {
				n = (n + 1) % coverNumbers
			}
			taken[n] = true
			named[p.sha] = fmt.Sprintf("PIONEER/Artwork/%05d/a%d", n%coverFolders+1, n)
			l.pictures[named[p.sha]+".jpg"] = []File{
				l.cover(p.track, p.index, p.sha, named[p.sha]+".jpg", small, p.size/4),
				l.cover(p.track, p.index, p.sha, named[p.sha]+"_m.jpg", large, p.size),
			}
		}
		l.covers[p.track] = named[p.sha] + ".jpg"
	}
	return nil
}

func (l *loader) cover(track string, index int64, sha, path string, side int, size int64) File {
	return File{
		Key: digest(artworkVersion, sha, fmt.Sprint(side)),
		Make: func(ctx context.Context) ([]byte, error) {
			data, err := l.picture(ctx, track, index)
			if err != nil {
				return nil, err
			}
			return fit(data, side)
		},
		Path: path, Size: size,
	}
}

func (l *loader) picture(ctx context.Context, track string, index int64) ([]byte, error) {
	var data []byte
	err := l.db.QueryRowContext(ctx, `SELECT data FROM artwork_files WHERE track_uuid = ? AND file_index = ?`, track, index).Scan(&data)
	return data, errors.Wrap(err, "artwork")
}

// ! fit makes a JPEG no larger than side in either direction. A picture that can't be read becomes a blank
// ! one, because the databases already point at it.
func fit(data []byte, side int) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	readable := err == nil && cfg.Width > 0 && cfg.Height > 0 && cfg.Width <= maxPixels/cfg.Height
	if readable && format == "jpeg" && max(cfg.Width, cfg.Height) <= side {
		return data, nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, side, side))
	if readable {
		if longest := max(cfg.Width, cfg.Height); longest > side {
			cfg.Width, cfg.Height = max(cfg.Width*side/longest, 1), max(cfg.Height*side/longest, 1)
		}
		dst = image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	}
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	if readable {
		if src, _, err := image.Decode(bytes.NewReader(data)); err == nil {
			draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
		}
	}
	var out bytes.Buffer
	err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality})
	return out.Bytes(), errors.Wrap(err, "artwork")
}
