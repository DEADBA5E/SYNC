package anlz_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/DEADBA5E/SYNC/anlz"
)

const audio = "/Contents/Test/Café.mp3"

func saved(t *testing.T, ext string) []byte {
	t.Helper()
	b, err := os.ReadFile("../internal/fixture/click/ANLZ0000." + ext)
	require.NoError(t, err)
	return b
}

func tags(t *testing.T, b []byte) (names []string, data map[string][][]byte) {
	t.Helper()
	data = map[string][][]byte{}
	require.Equal(t, len(b), int(binary.BigEndian.Uint32(b[8:])))
	for off := 28; off < len(b); {
		n := int(binary.BigEndian.Uint32(b[off+8:]))
		name := string(b[off : off+4])
		names, data[name] = append(names, name), append(data[name], b[off:off+n])
		off += n
	}
	return names, data
}

func TestDir(t *testing.T) {
	t.Run("rekordbox", func(t *testing.T) {
		for _, tc := range []struct{ name, path, want string }{
			{name: "hard coded", path: "/Contents/make_test_stick/Test stick/01 Grid 128 Am.mp3", want: "PIONEER/USBANLZ/P008/00000088"},
			{name: "long", path: "/Contents/Various Artists/The WIRED CD _ Rip. Sample. Mash. Share_/12.mp3", want: "PIONEER/USBANLZ/P03F/000022D7"},
		} {
			t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, anlz.Dir(tc.path)) })
		}
	})
}

func TestRewrite(t *testing.T) {
	cues := []anlz.Cue{
		{Hot: 4, LoopMs: anlz.NoLoop, TimeMs: 4000}, {Color: anlz.Color{Code: 1, Red: 255}, Hot: 1, LoopMs: anlz.NoLoop, TimeMs: 1000},
		{Comment: "Drop", LoopMs: 9000, TimeMs: 8000}, {LoopMs: anlz.NoLoop, TimeMs: 2000},
	}
	t.Run("tags", func(t *testing.T) {
		for _, tc := range []struct {
			ext  string
			want []string
		}{
			{ext: "2EX", want: []string{"PPTH", "PWV7", "PWV6", "PWVC"}},
			{ext: "DAT", want: []string{"PPTH", "PVBR", "PQTZ", "PWAV", "PWV2", "PCOB", "PCOB"}},
			{ext: "EXT", want: []string{"PPTH", "PWV3", "PCOB", "PCOB", "PCO2", "PCO2", "PQT2", "PWV5", "PWV4", "PSSI"}},
		} {
			t.Run(tc.ext, func(t *testing.T) {
				b, err := anlz.Rewrite(saved(t, tc.ext), tc.ext, audio, cues, nil)
				require.NoError(t, err)
				names, _ := tags(t, b)
				require.Equal(t, tc.want, names)
				got, err := anlz.Audio(b)
				require.NoError(t, err)
				require.Equal(t, audio, got)
				again, err := anlz.Rewrite(b, tc.ext, audio, cues, nil)
				require.NoError(t, err)
				require.Equal(t, b, again)
			})
		}
	})
	t.Run("cues", func(t *testing.T) {
		b, err := anlz.Rewrite(saved(t, "EXT"), "EXT", audio, cues, nil)
		require.NoError(t, err)
		_, got := tags(t, b)
		counts := func(name string, at int) (out []uint16) {
			for _, d := range got[name] {
				out = append(out, binary.BigEndian.Uint16(d[at:]))
			}
			return out
		}
		require.Equal(t, []uint16{1, 0}, counts("PCOB", 18))
		require.Equal(t, []uint16{2, 2}, counts("PCO2", 16))
		memory := got["PCO2"][1]
		require.Equal(t, uint32(2000), binary.BigEndian.Uint32(memory[20+0x14:]))
		require.Equal(t, byte(2), memory[20+0x58+0x10])
		require.True(t, bytes.Contains(memory, []byte("\x00D\x00r\x00o\x00p\x00\x00")))
	})
	t.Run("colors", func(t *testing.T) {
		b, err := anlz.Rewrite(saved(t, "EXT"), "EXT", audio, cues, nil)
		require.NoError(t, err)
		plain := []anlz.Cue{{Hot: 1, LoopMs: anlz.NoLoop, TimeMs: 1000}}
		b, err = anlz.Rewrite(b, "EXT", audio, plain, nil)
		require.NoError(t, err)
		_, got := tags(t, b)
		require.Equal(t, []byte{1, 255, 0, 0}, got["PCO2"][0][20+0x2c:][:4])
	})
	t.Run("silence", func(t *testing.T) {
		b, err := anlz.Rewrite(saved(t, "DAT"), "DAT", audio, nil, nil)
		require.NoError(t, err)
		_, got := tags(t, b)
		for _, v := range got["PWAV"][0][20:] {
			require.NotZero(t, v&0x1f)
		}
	})
	t.Run("rejects", func(t *testing.T) {
		for _, tc := range []struct {
			ext  string
			in   []byte
			name string
			want string
		}{
			{ext: "TXT", in: saved(t, "DAT"), name: "extension", want: "unknown extension"},
			{ext: "DAT", in: []byte("nothing like it"), name: "other file", want: "not an analysis file"},
			{ext: "DAT", in: saved(t, "DAT")[:900], name: "cut short", want: "overruns"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := anlz.Rewrite(tc.in, tc.ext, audio, nil, nil)
				require.ErrorContains(t, err, tc.want)
			})
		}
	})
}
