package library

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNamer(t *testing.T) {
	t.Run("name", func(t *testing.T) {
		long := strings.Repeat("é", 120)
		for _, tc := range []struct {
			in   []string
			name string
			want []string
		}{
			{in: []string{"House/one.mp3"}, name: "kept", want: []string{"Contents/House/one.mp3"}},
			{in: []string{"Contents/A/one.mp3"}, name: "from another drive", want: []string{"Contents/A/one.mp3"}},
			{in: []string{"A/x.mp3", "a/X.mp3", "a/y.mp3"}, name: "only case differs", want: []string{"Contents/A/x.mp3", "Contents/A/X-2.mp3", "Contents/A/y.mp3"}},
			{in: []string{"Cafe\u0301/x.mp3", "Café/x.mp3"}, name: "only accents differ", want: []string{"Contents/Café/x.mp3", "Contents/Café/x-2.mp3"}},
			{in: []string{`AC:DC/What?. /a"b.mp3`}, name: "not allowed on FAT", want: []string{"Contents/AC_DC/What_/a_b.mp3"}},
			{in: []string{"CON/com4.txt/aux.mp3"}, name: "reserved", want: []string{"Contents/_CON/_com4.txt/_aux.mp3"}},
			{in: []string{"../../etc/x.mp3"}, name: "outside", want: []string{"Contents/etc/x.mp3"}},
			{in: []string{long + ".mp3"}, name: "long name", want: []string{"Contents/" + strings.Repeat("é", 43) + "~" + short(long)[:8] + ".mp3"}},
			{in: []string{`A/one.m?3`, "A/two.mp3 ", "A/three."}, name: "extension not allowed on FAT", want: []string{"Contents/A/one.m_3", "Contents/A/two.mp3", "Contents/A/three"}},
			{in: []string{"A/one." + long}, name: "long extension", want: []string{"Contents/A/one." + strings.Repeat("é", 43) + "~" + short("one." + long)[:8]}},
			{in: []string{strings.Repeat("folder/", 40) + "x.mp3"}, name: "deep", want: []string{"Contents/Long names/" + short(strings.Repeat("folder/", 40)+"x.mp3") + ".mp3"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				n := newNamer()
				var got []string
				for _, p := range tc.in {
					got = append(got, n.name(p))
				}
				require.Equal(t, tc.want, got)
			})
		}
	})
	t.Run("analysis", func(t *testing.T) {
		n := newNamer()
		require.Equal(t, "P/1/ANLZ0000", n.analysis("P/1"))
		require.Equal(t, "P/1/ANLZ0001", n.analysis("P/1"))
	})
}
