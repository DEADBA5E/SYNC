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
				back, err := pdb.Read(b)
				require.NoError(t, err)
				require.Len(t, back.Tables["content"].Rows, n)
				require.Equal(t, []onelib.Row{{"image_id": int64(1), "path": "/PIONEER/Artwork/00001/a1.jpg"}}, back.Tables["image"].Rows)
				for i, r := range back.Tables["content"].Rows {
					require.Equal(t, onelib.Row{
						"analysisDataFilePath": fmt.Sprintf("/PIONEER/USBANLZ/P000/%08X/ANLZ0000.DAT", i), "content_id": int64(i + 1), "fileName": "x.mp3", "fileSize": int64(0), "path": fmt.Sprintf("/Contents/%d é.mp3", i),
					}, r)
				}
			})
		}
	})
	t.Run("histories", func(t *testing.T) {
		in := tables(3, "x")
		in.Tables["history"] = &onelib.Table{Rows: []onelib.Row{{"history_id": int64(1), "name": "HISTORY 001"}, {"history_id": int64(2), "name": "HISTORY 002"}}}
		in.Tables["history_content"] = &onelib.Table{}
		for i := range int64(900) {
			in.Tables["history_content"].Rows = append(in.Tables["history_content"].Rows, onelib.Row{"content_id": i%3 + 1, "history_id": i/600 + 1, "sequenceNo": i%600 + 1})
		}
		b, err := pdb.Build(in)
		require.NoError(t, err)
		back, err := pdb.Read(b)
		require.NoError(t, err)
		for _, name := range []string{"history", "history_content"} {
			require.Equal(t, in.Tables[name].Rows, back.Tables[name].Rows)
		}
	})
	t.Run("no room for a comment", func(t *testing.T) {
		in := tables(1, strings.Repeat("é", 250))
		for _, name := range []string{"fileName", "isrc", "subtitle"} {
			in.Tables["content"].Rows[0][name] = strings.Repeat("é", 250)
		}
		b, err := pdb.Build(in)
		require.NoError(t, err)
		back, err := pdb.Read(b)
		require.NoError(t, err)
		require.Equal(t, "/Contents/0 é.mp3", back.Tables["content"].Rows[0]["path"])
		in.Tables["content"].Rows[0]["path"] = strings.Repeat("é", 1000)
		_, err = pdb.Build(in)
		require.ErrorContains(t, err, "is too long")
	})
	t.Run("long title", func(t *testing.T) {
		b, err := pdb.Build(tables(1, strings.Repeat("🎵", 4000)))
		require.NoError(t, err)
		require.Equal(t, 1, rows(t, b)[0])
	})
}

func TestRead(t *testing.T) {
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
				_, err := pdb.Read(tc.in)
				require.Error(t, err)
			})
		}
	})
}

func TestRetag(t *testing.T) {
	t.Run("follows tracks", func(t *testing.T) {
		const page, slots, rowSize = 4096, 3, 16
		le := binary.LittleEndian
		ext := make([]byte, 3*page)
		le.PutUint32(ext[4:], page)
		le.PutUint32(ext[8:], 1)
		copy(ext[28:], []byte{4, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 2, 0, 0, 0})
		index, data := ext[page:2*page], ext[2*page:]
		le.PutUint32(index[8:], 4)
		le.PutUint32(index[12:], 2)
		index[0x1b] = 0x64
		le.PutUint32(data[8:], 4)
		le.PutUint32(data[0x18:], 0x24<<24|slots<<13|slots)
		le.PutUint16(data[page-4:], 1<<slots-1)
		for i := range slots {
			le.PutUint16(data[page-6-2*i:], uint16(i*rowSize))
			le.PutUint32(data[0x28+i*rowSize+4:], uint32(i+1))
		}
		out, err := pdb.Retag(ext, map[int64]int64{1: 9, 3: 1})
		require.NoError(t, err)
		got := out[2*page:]
		require.Equal(t, uint32(0x24<<24|2<<13|slots), le.Uint32(got[0x18:]))
		require.Equal(t, uint16(0b101), le.Uint16(got[page-4:]))
		require.Equal(t, []uint32{9, 2, 1}, []uint32{le.Uint32(got[0x2c:]), le.Uint32(got[0x3c:]), le.Uint32(got[0x4c:])})
		require.Equal(t, uint32(1), le.Uint32(data[0x2c:]))
	})
	t.Run("rejects other files", func(t *testing.T) {
		_, err := pdb.Retag([]byte("mine"), nil)
		require.Error(t, err)
	})
}
