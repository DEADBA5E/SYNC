package command

import (
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/DEADBA5E/SYNC/internal/fixture"
)

func TestCompanions(t *testing.T) {
	if testing.Short() {
		t.Skip("makes disk images")
	}
	t.Run("on", func(t *testing.T) {
		for _, tc := range []struct{ format, name string }{
			{format: "ExFAT", name: "exFAT"},
			{format: "MS-DOS FAT32", name: "FAT32"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				image := filepath.Join(t.TempDir(), "usb.dmg")
				hdiutil(t, "create", "-size", "100m", "-fs", tc.format, "-layout", "MBRSPUD", "-volname", "TEST", image)
				hdiutil(t, "attach", image, "-nobrowse", "-mountpoint", r.drive)
				t.Cleanup(func() { hdiutil(t, "detach", "-force", r.drive) })
				r.export("-verify")
				require.Empty(t, companions(t, r.drive))
				require.NoError(t, fixture.Tracks(r.music, "New/four.wav"))
				require.NoError(t, fixture.Sync(t.Context(), r.db, r.music))
				r.change(`UPDATE tracks SET title = 'New'`)
				r.export("-verify")
				require.Empty(t, companions(t, r.drive))
				require.Len(t, r.paths(), 4)
			})
		}
	})
}

func hdiutil(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.Command("hdiutil", args...).CombinedOutput()
	require.NoError(t, err, string(out))
}

func companions(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	for _, top := range []string{"Contents", "PIONEER"} {
		require.NoError(t, filepath.WalkDir(filepath.Join(root, top), func(file string, d fs.DirEntry, err error) error {
			if err == nil && strings.HasPrefix(d.Name(), "._") {
				out = append(out, file)
			}
			return err
		}))
	}
	return out
}
