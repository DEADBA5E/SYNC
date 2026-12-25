package command

import (
	"fmt"
	"io/fs"
	"os"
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
				format(t, tc.format, r.drive)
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

// ! BenchmarkExport writes new drives, on a disk image so that macOS's own FAT driver is part of it.
func BenchmarkExport(b *testing.B) {
	const tracks = 200
	var more []string
	for i := range tracks {
		more = append(more, fmt.Sprintf("Album %d/%d.wav", i/10, i))
	}
	r := newRig(b, more...)
	format(b, "MS-DOS FAT32", r.drive)
	top := r.drive
	for i := 0; b.Loop(); i++ {
		r.drive = filepath.Join(top, fmt.Sprint(i))
		require.NoError(b, os.Mkdir(r.drive, 0o755))
		r.export()
	}
}

// ! format mounts a new, empty drive on a folder.
func format(t testing.TB, system, folder string) {
	t.Helper()
	image := filepath.Join(t.TempDir(), "usb.dmg")
	hdiutil(t, "create", "-size", "1g", "-type", "SPARSE", "-fs", system, "-layout", "MBRSPUD", "-volname", "TEST", image)
	hdiutil(t, "attach", image+".sparseimage", "-nobrowse", "-mountpoint", folder)
	t.Cleanup(func() { hdiutil(t, "detach", "-force", folder) })
}

func hdiutil(t testing.TB, args ...string) {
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
