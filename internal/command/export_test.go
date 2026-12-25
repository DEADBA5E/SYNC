package command

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/DEADBA5E/CDB/onelib"
	"github.com/DEADBA5E/CDB/source"
	"github.com/stretchr/testify/require"

	"github.com/DEADBA5E/SYNC/internal/drive"
	"github.com/DEADBA5E/SYNC/internal/fixture"
	"github.com/DEADBA5E/SYNC/internal/library"
	"github.com/DEADBA5E/SYNC/pdb"
)

type rig struct {
	db    *sql.DB
	drive string
	music string
	t     *testing.T
}

func newRig(t *testing.T) rig {
	t.Helper()
	r := rig{drive: t.TempDir(), music: t.TempDir(), t: t}
	require.NoError(t, fixture.Tracks(r.music, "House/one.wav", "House/two.wav", "Techno/three.wav"))
	r.write(filepath.Join(r.music, "Set.m3u8"), "Techno/three.wav\nHouse/one.wav\n")
	db, err := fixture.Library(t.Context(), r.music)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	r.db = db
	return r
}

func (r rig) write(file, text string) {
	r.t.Helper()
	require.NoError(r.t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(r.t, os.WriteFile(file, []byte(text), 0o644))
}

func (r rig) export(args ...string) string {
	r.t.Helper()
	code, stdout, stderr := output(r.t, append([]string{"export", "-o", r.drive}, append(args, r.music)...)...)
	require.Zero(r.t, code, stderr)
	return stdout
}

func (r rig) on(p string) string { return filepath.Join(r.drive, filepath.FromSlash(p)) }

func (r rig) tables() onelib.Tables {
	r.t.Helper()
	t, err := onelib.ReadFile(r.t.Context(), r.on(onelib.LibraryPath))
	require.NoError(r.t, err)
	return t
}

func (r rig) paths() []any {
	r.t.Helper()
	var out []any
	for _, row := range r.tables().Tables["content"].Rows {
		out = append(out, row["path"])
		require.FileExists(r.t, r.on(row["path"].(string)))
		require.FileExists(r.t, r.on(row["analysisDataFilePath"].(string)))
	}
	return out
}

func TestExport(t *testing.T) {
	t.Run("writes", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes many drives")
		}
		for _, tc := range []struct {
			change func(r rig)
			name   string
			paths  []any
			want   string
		}{
			{change: func(rig) {}, name: "nothing new", paths: []any{"/Contents/House/one.wav", "/Contents/House/two.wav", "/Contents/Techno/three.wav"}, want: "0 files to write (0 B), 0 to move, 0 to remove, 14 up to date"},
			{change: func(r rig) {
				_, err := r.db.Exec(`UPDATE tracks SET title = 'New' WHERE file_name = 'one.wav'`)
				require.NoError(r.t, err)
			}, name: "tag", paths: []any{"/Contents/House/one.wav", "/Contents/House/two.wav", "/Contents/Techno/three.wav"}, want: "2 files to write (0 B), 0 to move, 0 to remove, 14 up to date"},
			{change: func(r rig) {
				_, err := r.db.Exec(`UPDATE cues SET time_ms = time_ms + 1 WHERE analysis_uuid = (SELECT min(uuid) FROM analyses)`)
				require.NoError(r.t, err)
			}, name: "cue", paths: []any{"/Contents/House/one.wav", "/Contents/House/two.wav", "/Contents/Techno/three.wav"}, want: "0 to move, 0 to remove, 11 up to date"},
			{change: func(r rig) {
				require.NoError(r.t, os.Rename(filepath.Join(r.music, "House"), filepath.Join(r.music, "Disco")))
				require.NoError(r.t, fixture.Sync(r.t.Context(), r.db, r.music))
			}, name: "renamed folder", paths: []any{"/Contents/Disco/one.wav", "/Contents/Disco/two.wav", "/Contents/Techno/three.wav"}, want: "2 to move, 6 to remove"},
			{change: func(r rig) {
				require.NoError(r.t, os.Remove(filepath.Join(r.music, "House/one.wav")))
			}, name: "removed track", paths: []any{"/Contents/House/two.wav", "/Contents/Techno/three.wav"}, want: "0 to move, 4 to remove, 10 up to date"},
			{change: func(r rig) { require.NoError(r.t, os.Remove(r.on("Contents/House/one.wav"))) }, name: "lost on the drive", paths: []any{"/Contents/House/one.wav", "/Contents/House/two.wav", "/Contents/Techno/three.wav"}, want: "1 files to write"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.export()
				tc.change(r)
				require.Contains(t, r.export("-verify"), tc.want)
				require.Equal(t, tc.paths, r.paths())
				require.Contains(t, r.export(), "0 files to write (0 B), 0 to move, 0 to remove")
				entries, err := os.ReadDir(r.on("PIONEER"))
				require.NoError(t, err)
				require.Len(t, entries, 4)
			})
		}
	})
	t.Run("playlist", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		got := r.tables().Tables
		require.Equal(t, "Set", got["playlist"].Rows[0]["name"])
		var order []any
		for _, e := range got["playlist_content"].Rows {
			order = append(order, got["content"].Rows[e["content_id"].(int64)-1]["path"])
		}
		require.Equal(t, []any{"/Contents/Techno/three.wav", "/Contents/House/one.wav"}, order)
	})
	t.Run("part of a library", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		code, _, stderr := output(t, "export", "-o", r.drive, filepath.Join(r.music, "House"))
		require.Zero(t, code, stderr)
		require.Equal(t, []any{"/Contents/House/one.wav", "/Contents/House/two.wav"}, r.paths())
	})
	t.Run("one database", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		require.Contains(t, r.export("-format", "onelibrary"), "1 to remove")
		require.NoFileExists(t, r.on(pdb.Path))
		require.FileExists(t, r.on(onelib.LibraryPath))
	})
	t.Run("only a plan", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		require.Contains(t, r.export("-n"), "+ Contents/House/one.wav\n")
		entries, err := os.ReadDir(r.drive)
		require.NoError(t, err)
		require.Empty(t, entries)
	})
	t.Run("protects", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes many drives")
		}
		for _, tc := range []struct{ file, name, want string }{
			{file: pdb.Path, name: "another library", want: "a library that deadsync didn't write"},
			{file: "Contents/House/one.wav", name: "another file", want: "1 files that deadsync didn't write"},
			{file: "PIONEER/deadsync.json", name: "damaged list", want: "is damaged"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.write(r.on(tc.file), "mine")
				r.write(r.on("Contents/keep.wav"), "mine")
				code, _, stderr := output(t, "export", "-o", r.drive, r.music)
				require.Equal(t, 1, code)
				require.Contains(t, stderr, tc.want)
				require.Contains(t, stderr, "-force")
				r.export("-force", "-verify")
				require.FileExists(t, r.on("Contents/keep.wav"))
			})
		}
	})
}

func TestStop(t *testing.T) {
	t.Run("keeps the old library", func(t *testing.T) {
		r := newRig(t)
		r.export()
		before, err := os.ReadFile(r.on(onelib.LibraryPath))
		require.NoError(t, err)
		require.NoError(t, fixture.Tracks(r.music, "New/a.wav", "New/b.wav", "New/c.wav", "New/d.wav", "New/e.wav", "New/f.wav"))
		require.NoError(t, os.Remove(filepath.Join(r.music, "House/one.wav")))
		require.NoError(t, fixture.Sync(t.Context(), r.db, r.music))
		found, err := source.Resolve(t.Context(), []string{r.music})
		require.NoError(t, err)
		e, err := library.Load(t.Context(), r.db, found[0], filepath.Base(r.drive))
		require.NoError(t, err)
		p, err := drive.NewPlan(t.Context(), r.drive, e, drive.Options{OneLibrary: true, PDB: true})
		require.NoError(t, err)
		ctx, stop := context.WithCancel(t.Context())
		err = p.Run(ctx, func(done, _ int64, _ string) {
			if done > 0 {
				stop()
			}
		})
		require.ErrorIs(t, err, context.Canceled)
		after, err := os.ReadFile(r.on(onelib.LibraryPath))
		require.NoError(t, err)
		require.Equal(t, before, after)
		require.Len(t, r.paths(), 3)
		require.NoDirExists(t, r.on("PIONEER/.deadsync"))
		r.export("-verify")
		require.Len(t, r.paths(), 8)
	})
}

func TestVerify(t *testing.T) {
	t.Run("finds", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes many drives")
		}
		for _, tc := range []struct {
			harm func(r rig)
			name string
			want string
		}{
			{harm: func(r rig) { r.write(r.on("Contents/House/one.wav"), "noise") }, name: "changed audio", want: "Contents/House/one.wav: differs from what was copied"},
			{harm: func(r rig) { require.NoError(r.t, os.Remove(r.on("Contents/House/one.wav"))) }, name: "missing audio", want: "Contents/House/one.wav: is missing"},
			{harm: func(r rig) { r.write(r.on(onelib.LibraryPath), "noise") }, name: "damaged OneLibrary", want: "exportLibrary.db: can't be read"},
			{harm: func(r rig) { r.write(r.on(pdb.Path), "noise") }, name: "damaged PDB", want: "export.pdb: can't be read"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.export()
				tc.harm(r)
				code, _, stderr := output(t, "verify", r.drive)
				require.Equal(t, 1, code)
				require.Contains(t, stderr, tc.want)
				r.export("-verify")
			})
		}
	})
	t.Run("a player's changes", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		tables := r.tables()
		tables.Tables["history"].Rows = append(tables.Tables["history"].Rows, onelib.Row{"history_id": int64(1), "name": "HISTORY 001"})
		require.NoError(t, onelib.WriteFile(t.Context(), r.on(onelib.LibraryPath), tables))
		code, _, stderr := output(t, "verify", r.drive)
		require.Zero(t, code, stderr)
	})
	t.Run("nothing to check", func(t *testing.T) {
		code, _, stderr := output(t, "verify", t.TempDir())
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "no library written by deadsync")
	})
}
