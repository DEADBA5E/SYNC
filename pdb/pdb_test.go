package pdb_test

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/DEADBA5E/CDB/onelib"
	"github.com/stretchr/testify/require"

	"github.com/DEADBA5E/SYNC/pdb"
)

func tables(n int, title string) onelib.Tables {
	t := onelib.Tables{Tables: map[string]*onelib.Table{
		"artist":           {Rows: []onelib.Row{{"artist_id": int64(1), "name": "Björk"}}},
		"content":          {},
		"image":            {Rows: []onelib.Row{{"image_id": int64(1), "path": "/PIONEER/Artwork/00001/a1.jpg"}}},
		"playlist":         {Rows: []onelib.Row{{"attribute": int64(0), "name": "All", "playlist_id": int64(1), "sequenceNo": int64(0)}}},
		"playlist_content": {},
		"property":         {Rows: []onelib.Row{{"createdDate": "2026-12-25", "deviceName": "USB é"}}},
	}}
	for i := range int64(n) {
		t.Tables["content"].Rows = append(t.Tables["content"].Rows, onelib.Row{
			"analysisDataFilePath": fmt.Sprintf("/PIONEER/USBANLZ/P000/%08X/ANLZ0000.DAT", i), "artist_id_artist": int64(1), "content_id": i + 1,
			"djComment": strings.Repeat("é", 5000), "fileName": "x.mp3", "image_id": int64(1), "path": fmt.Sprintf("/Contents/%d é.mp3", i), "title": title,
		})
		t.Tables["playlist_content"].Rows = append(t.Tables["playlist_content"].Rows, onelib.Row{"content_id": i + 1, "playlist_id": int64(1), "sequenceNo": i + 1})
	}
	return t
}

func rows(t *testing.T, b []byte) map[uint32]int {
	t.Helper()
	const page, dataFlag = 4096, 0x40
	le := binary.LittleEndian
	out := map[uint32]int{}
	for i := range le.Uint32(b[8:]) {
		entry := b[28+16*i:]
		kind, at, last := le.Uint32(entry), le.Uint32(entry[8:]), le.Uint32(entry[12:])
		seen := map[uint32]bool{}
		for {
			require.False(t, seen[at], "table %d loops", kind)
			require.Less(t, int(at), len(b)/page)
			seen[at] = true
			p := b[at*page:][:page]
			require.Equal(t, []uint32{at, kind}, []uint32{le.Uint32(p[4:]), le.Uint32(p[8:])})
			if p[0x1b]&dataFlag == 0 {
				out[kind] += int(le.Uint32(p[0x18:]) >> 13 & 0x7ff)
			}
			if at == last {
				break
			}
			at = le.Uint32(p[12:])
		}
		require.GreaterOrEqual(t, int(le.Uint32(entry[4:])), 1)
	}
	return out
}

func TestBuild(t *testing.T) {
	t.Run("rows", func(t *testing.T) {
		for _, tc := range []struct {
			n    int
			name string
		}{{n: 0, name: "none"}, {n: 1, name: "one"}, {n: 700, name: "many"}} {
			t.Run(tc.name, func(t *testing.T) {
				n := tc.n
				b, err := pdb.Build(tables(n, "Jóga"))
				require.NoError(t, err)
				got := rows(t, b)
				require.Equal(t, []int{n, 1, 1, n, 1, 1}, []int{got[0], got[2], got[7], got[8], got[13], got[19]})
				files, err := pdb.Files(b)
				require.NoError(t, err)
				require.Len(t, files, 2*n+1)
				if n > 0 {
					require.Subset(t, files, []string{"/Contents/0 é.mp3", "/PIONEER/Artwork/00001/a1.jpg", fmt.Sprintf("/PIONEER/USBANLZ/P000/%08X/ANLZ0000.DAT", n-1)})
				}
			})
		}
	})
	t.Run("long title", func(t *testing.T) {
		b, err := pdb.Build(tables(1, strings.Repeat("🎵", 4000)))
		require.NoError(t, err)
		require.Equal(t, 1, rows(t, b)[0])
	})
}

func TestFiles(t *testing.T) {
	t.Run("rejects", func(t *testing.T) {
		good, err := pdb.Build(tables(3, "x"))
		require.NoError(t, err)
		noise := append([]byte(nil), good...)
		for i := 4096; i < len(noise); i++ {
			if i%4096 >= 0x1c {
				noise[i] = 0xfe
			}
		}
		for _, tc := range []struct {
			in   []byte
			name string
		}{{in: nil, name: "empty"}, {in: good[:5000], name: "cut short"}, {in: noise, name: "noise"}} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := pdb.Files(tc.in)
				require.Error(t, err)
			})
		}
	})
}
