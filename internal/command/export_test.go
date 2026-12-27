package command

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DEADBA5E/CDB/cdbtest"
	"github.com/DEADBA5E/CDB/onelib"
	"github.com/DEADBA5E/CDB/pdb"
	"github.com/DEADBA5E/CDB/source"
	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/require"

	"github.com/DEADBA5E/SYNC/internal/drive"
	"github.com/DEADBA5E/SYNC/internal/library"
)

type rig struct {
	db    *sql.DB
	drive string
	music string
	t     testing.TB
}

func newRig(t testing.TB, more ...string) rig {
	t.Helper()
	r := rig{drive: t.TempDir(), music: t.TempDir(), t: t}
	require.NoError(t, cdbtest.Tracks(r.music, append([]string{"House/one.wav", "House/two.wav", "Techno/three.wav"}, more...)...))
	r.write(filepath.Join(r.music, "Set.m3u8"), "Techno/three.wav\nHouse/one.wav\n")
	db, err := cdbtest.Library(t.Context(), r.music)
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
				require.NoError(r.t, cdbtest.Sync(r.t.Context(), r.db, r.music))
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
	t.Run("analysis changed", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes a drive six times")
		}
		t.Parallel()
		r := newRig(t)
		r.change(`UPDATE analysis_files SET sha256 = NULL`)
		r.export()
		require.Contains(t, r.export(), "0 files to write")
		r.change(`INSERT INTO vbr_info (analysis_uuid, entries) SELECT min(uuid), x'0102030405' FROM analyses`)
		require.Contains(t, r.export(), "1 files to write")
		r.change(`UPDATE vbr_info SET entries = x'0102030406'`)
		require.Contains(t, r.export(), "1 files to write")
		var uuid string
		var data []byte
		require.NoError(t, r.db.QueryRow(`SELECT analysis_uuid, data FROM analysis_files WHERE kind = '2EX' LIMIT 1`).Scan(&uuid, &data))
		data[len(data)-1]++
		_, err := r.db.Exec(`UPDATE analysis_files SET data = ? WHERE kind = '2EX' AND analysis_uuid = ?`, data, uuid)
		require.NoError(t, err)
		require.Contains(t, r.export(), "1 files to write")
		require.Contains(t, r.export("-verify"), "0 files to write")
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
	t.Run("cues", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.change(`UPDATE cues SET comment = 'Drop', color_code = 3, loop_time_ms = 9000, time_ms = 8000 WHERE hot_cue = 5`)
		r.export()
		b, err := os.ReadFile(r.on(strings.TrimSuffix(r.tables().Tables["content"].Rows[0]["analysisDataFilePath"].(string), "DAT") + "EXT"))
		require.NoError(t, err)
		at := bytes.Index(b, []byte("PCP2\x00\x00\x00\x10\x00\x00\x00\x64\x00\x00\x00\x04"))
		require.Positive(t, at, "rekordbox saves hot cue D as 5, and players read it as 4")
		require.Equal(t, []byte{2, 0, 0x03, 0xe8, 0, 0, 0x1f, 0x40, 0, 0, 0x23, 0x28, 0}, b[at+0x10:at+0x1d])
		require.True(t, bytes.HasPrefix(b[at+0x2c:], []byte("\x00D\x00r\x00o\x00p\x00\x00\x03\x00\x38\xff")))
	})
	t.Run("ids", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		seen := map[any]bool{}
		for _, row := range r.tables().Tables["content"].Rows {
			require.Equal(t, []any{int64(41), int64(788224)}, []any{row["analysedBits"], row["contentLink"]})
			require.Equal(t, []any{int64(1), int64(1)}, []any{row["isHotCueAutoLoadOn"], row["isKuvoDeliverStatusOn"]})
			require.Positive(t, row["masterContentId"])
			require.Positive(t, row["masterDbId"])
			seen[row["masterContentId"]] = true
		}
		require.Len(t, seen, 3)
	})
	t.Run("playlist folders", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.write(filepath.Join(r.music, "Sets/A.m3u8"), "../House/one.wav\n")
		r.write(filepath.Join(r.music, "Sets/B.m3u8"), "../House/two.wav\n")
		require.NoError(t, cdbtest.Sync(t.Context(), r.db, r.music))
		r.change(`INSERT INTO catalog_playlists (catalog_uuid, kind, name, position, uuid) SELECT catalog_uuid, 'folder', 'Sets', 9, 'sets' FROM catalog_playlists LIMIT 1`)
		r.change(`UPDATE catalog_playlists SET parent_uuid = 'sets' WHERE name IN ('A', 'B')`)
		r.export()
		type list struct{ attribute, parent, place any }
		names, got := map[any]string{int64(0): ""}, map[string]list{}
		rows := r.tables().Tables["playlist"].Rows
		for _, row := range rows {
			names[row["playlist_id"]] = row["name"].(string)
		}
		for _, row := range rows {
			got[row["name"].(string)] = list{attribute: row["attribute"], parent: names[row["playlist_id_parent"]], place: row["sequenceNo"]}
		}
		require.Equal(t, "Sets", got["A"].parent)
		require.Equal(t, "Sets", got["B"].parent)
		require.Equal(t, int64(1), got["Sets"].attribute)
		require.NotEqual(t, got["A"].place, got["B"].place)
		require.NotEqual(t, got["Set"].place, got["Sets"].place)
	})
	t.Run("shared library", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes a drive and reads both databases")
		}
		t.Parallel()
		r := rig{drive: t.TempDir(), music: t.TempDir(), t: t}
		db, err := cdbtest.Shared(t.Context(), r.music)
		require.NoError(t, err)
		require.NoError(t, db.Close())
		r.export("-verify")
		b, err := os.ReadFile(r.on(pdb.Path))
		require.NoError(t, err)
		old, err := pdb.ReadAll(b)
		require.NoError(t, err)
		want := cdbtest.SharedTracks()
		for i := range want {
			want[i].File = "/Contents/" + want[i].File
		}
		for _, tc := range []struct {
			name   string
			tables onelib.Tables
		}{{name: "OneLibrary", tables: r.tables()}, {name: "PDB", tables: old}} {
			t.Run(tc.name, func(t *testing.T) {
				tracks, playlists, err := cdbtest.FromTables(tc.tables, func(p string) ([]byte, error) { return os.ReadFile(r.on(p)) })
				require.NoError(t, err)
				require.Equal(t, want, tracks)
				require.Equal(t, cdbtest.SharedPlaylists(), playlists)
			})
		}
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
	t.Run("trusts the last export", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		require.NoError(t, os.Remove(r.on("Contents/House/one.wav")))
		require.Contains(t, r.export(), "0 files to write")
		require.Contains(t, r.export("-verify"), "1 files to write")
	})
	t.Run("drive pulled out", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		require.NoError(t, os.Remove(r.on("Contents/House/one.wav")))
		require.NoError(t, os.Mkdir(r.on("PIONEER/.deadsync"), 0o755))
		require.Contains(t, r.export(), "1 files to write")
		require.NoDirExists(t, r.on("PIONEER/.deadsync"))
		require.NoError(t, os.Mkdir(r.on("PIONEER/.deadsync"), 0o755))
		require.Contains(t, r.export(), "0 files to write")
		require.NoDirExists(t, r.on("PIONEER/.deadsync"))
		require.Len(t, r.paths(), 3)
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
			{file: "PIONEER/deadsync.db", name: "damaged list", want: "is damaged"},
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

func (r rig) library() library.Export {
	r.t.Helper()
	found, err := source.Resolve(r.t.Context(), []string{r.music})
	require.NoError(r.t, err)
	e, err := library.Load(r.t.Context(), r.db, found[0], filepath.Base(r.drive))
	require.NoError(r.t, err)
	return e
}

func (r rig) change(statement string) {
	r.t.Helper()
	_, err := r.db.Exec(statement)
	require.NoError(r.t, err)
}

// ! play puts histories and My Tags on a drive as a player and rekordbox do: 001 has all tracks in reverse, 002 only the first.
func (r rig) play() {
	r.t.Helper()
	t := r.tables()
	for name, rows := range map[string][]onelib.Row{
		"history":         {{"attribute": int64(0), "history_id": int64(1), "history_id_parent": int64(0), "name": "HISTORY 001", "sequenceNo": int64(1)}, {"attribute": int64(0), "history_id": int64(2), "history_id_parent": int64(0), "name": "HISTORY 002", "sequenceNo": int64(2)}},
		"history_content": {{"content_id": int64(3), "history_id": int64(1), "sequenceNo": int64(1)}, {"content_id": int64(2), "history_id": int64(1), "sequenceNo": int64(2)}, {"content_id": int64(1), "history_id": int64(1), "sequenceNo": int64(3)}, {"content_id": int64(1), "history_id": int64(2), "sequenceNo": int64(1)}},
		"myTag":           {{"attribute": int64(0), "myTag_id": int64(77), "myTag_id_parent": int64(0), "name": "Peak Time", "sequenceNo": int64(0)}},
		"myTag_content":   {{"content_id": int64(1), "myTag_id": int64(77)}, {"content_id": int64(3), "myTag_id": int64(77)}},
	} {
		t.Tables[name].Rows = rows
	}
	t.Tables["property"].Rows[0]["myTagMasterDBID"] = int64(42)
	b, err := pdb.Build(t)
	require.NoError(r.t, err)
	require.NoError(r.t, os.WriteFile(r.on(pdb.Path), b, 0o644))
	require.NoError(r.t, os.WriteFile(r.on(pdb.ExtPath), cdbtest.Tags(1, 3), 0o644))
	require.NoError(r.t, onelib.WriteFile(r.t.Context(), r.on(onelib.LibraryPath), t))
}

// ! tagged lists the tracks that an exportExt.pdb written by cdbtest.Tags has tags for, by their paths.
func (r rig) tagged(ids map[any]string) (out []string) {
	r.t.Helper()
	const page, rows = 4096, 2
	b, err := os.ReadFile(r.on(pdb.ExtPath))
	require.NoError(r.t, err)
	for i := range rows {
		if b[3*page-4]&(1<<i) != 0 {
			out = append(out, ids[int64(b[2*page+0x28+16*i+4])])
		}
	}
	return out
}

// ! numbered finds the path of each track by its number in the drive's export.pdb.
func (r rig) numbered() map[any]string {
	r.t.Helper()
	b, err := os.ReadFile(r.on(pdb.Path))
	require.NoError(r.t, err)
	t, err := pdb.Read(b)
	require.NoError(r.t, err)
	out := map[any]string{}
	for _, row := range t.Tables["content"].Rows {
		out[row["content_id"]] = row["path"].(string)
	}
	return out
}

func played(t onelib.Tables) map[string][]string {
	paths, names := map[any]string{}, map[any]string{}
	for _, r := range t.Tables["content"].Rows {
		paths[r["content_id"]] = r["path"].(string)
	}
	for _, r := range t.Tables["history"].Rows {
		names[r["history_id"]] = r["name"].(string)
	}
	out := map[string][]string{}
	for _, r := range t.Tables["history_content"].Rows {
		out[names[r["history_id"]]] = append(out[names[r["history_id"]]], paths[r["content_id"]])
	}
	if tags := t.Tables["myTag"]; tags != nil && len(tags.Rows) > 0 {
		for _, r := range t.Tables["myTag_content"].Rows {
			out["Peak Time"] = append(out["Peak Time"], paths[r["content_id"]])
		}
	}
	return out
}

func TestKeep(t *testing.T) {
	const one, two, three = "/Contents/House/one.wav", "/Contents/House/two.wav", "/Contents/Techno/three.wav"
	t.Run("what players added", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes many drives")
		}
		for _, tc := range []struct {
			args   []string
			change func(r rig)
			first  []string
			name   string
			said   string
			second []string
			tagged []string
		}{
			{change: func(r rig) { r.change(`UPDATE tracks SET title = 'New'`) }, first: []string{three, two, one}, name: "tag", said: "2 play histories and 1 My Tags are kept", second: []string{one}, tagged: []string{one, three}},
			{change: func(r rig) {
				require.NoError(r.t, os.Remove(filepath.Join(r.music, "House/one.wav")))
			}, first: []string{three, two}, name: "removed track", said: "2 plays of tracks that are no longer in the library", tagged: []string{three}},
			{change: func(r rig) {
				require.NoError(r.t, os.Rename(filepath.Join(r.music, "House"), filepath.Join(r.music, "Disco")))
				require.NoError(r.t, cdbtest.Sync(r.t.Context(), r.db, r.music))
			}, first: []string{three, "/Contents/Disco/two.wav", "/Contents/Disco/one.wav"}, name: "renamed folder", said: "2 play histories", second: []string{"/Contents/Disco/one.wav"}, tagged: []string{"/Contents/Disco/one.wav", three}},
			{args: []string{"-force"}, change: func(r rig) { require.NoError(r.t, os.Remove(r.on("PIONEER/deadsync.db"))) }, first: []string{three, two, one}, name: "another program's library", said: "2 play histories", second: []string{one}, tagged: []string{one, three}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.export()
				r.play()
				tc.change(r)
				require.Contains(t, r.export(append(tc.args, "-verify")...), tc.said)
				want := map[string][]string{"HISTORY 001": tc.first}
				if tc.second != nil {
					want["HISTORY 002"] = tc.second
				}
				b, err := os.ReadFile(r.on(pdb.Path))
				require.NoError(t, err)
				old, err := pdb.Read(b)
				require.NoError(t, err)
				require.Equal(t, want, played(old))
				require.Len(t, old.Tables["history"].Rows, len(want))
				ids := map[any]string{}
				for _, row := range old.Tables["content"].Rows {
					ids[row["content_id"]] = row["path"].(string)
				}
				require.Equal(t, tc.tagged, r.tagged(ids))
				want["Peak Time"] = tc.tagged
				got := r.tables()
				require.Equal(t, want, played(got))
				require.Equal(t, int64(42), got.Tables["property"].Rows[0]["myTagMasterDBID"])
			})
		}
	})
	t.Run("the order of a history", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		r.play()
		mixed := r.tables()
		slices.Reverse(mixed.Tables["history_content"].Rows)
		require.NoError(t, onelib.WriteFile(t.Context(), r.on(onelib.LibraryPath), mixed))
		r.change(`UPDATE tracks SET title = 'New'`)
		r.export()
		require.Equal(t, []string{three, two, one}, played(r.tables())["HISTORY 001"])
	})
	t.Run("a database that isn't wanted", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes many drives")
		}
		for _, tc := range []struct{ file, format, name string }{
			{file: pdb.Path, format: "onelibrary", name: "PDB"},
			{file: onelib.LibraryPath, format: "pdb", name: "OneLibrary"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.export()
				r.play()
				code, _, stderr := output(t, "export", "-format", tc.format, "-o", r.drive, r.music)
				require.Equal(t, 1, code)
				require.Contains(t, stderr, "would be lost with it")
				require.FileExists(t, r.on(tc.file))
				code, _, stderr = output(t, "export", "-force", "-format", tc.format, "-o", r.drive, r.music)
				require.Zero(t, code)
				require.Contains(t, stderr, "My Tags in "+tc.file+" are lost")
				require.NoFileExists(t, r.on(tc.file))
			})
		}
	})
	t.Run("damaged tags", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		r.play()
		r.write(r.on(pdb.ExtPath), "noise")
		r.change(`UPDATE tracks SET title = 'New'`)
		code, _, stderr := output(t, "export", "-o", r.drive, r.music)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "exportExt.pdb can't be read to keep")
		require.Contains(t, r.export("-force"), "2 play histories")
		require.NoFileExists(t, r.on(pdb.ExtPath))
	})
	t.Run("damaged tags found by verify", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes a drive three times")
		}
		t.Parallel()
		r := newRig(t)
		r.export()
		r.play()
		r.change(`UPDATE tracks SET title = 'New'`)
		r.export("-verify")
		require.NoError(t, os.WriteFile(r.on(pdb.ExtPath), cdbtest.Tags(2), 0o644))
		code, _, stderr := output(t, "verify", r.drive)
		require.Zero(t, code, stderr)
		r.write(r.on(pdb.ExtPath), "noise")
		code, _, stderr = output(t, "verify", r.drive)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "exportExt.pdb: can't be read")
		code, _, stderr = output(t, "export", "-verify", "-o", r.drive, r.music)
		require.Zero(t, code, stderr)
		require.Contains(t, stderr, "My Tags in "+pdb.ExtPath+" are lost")
		require.NoFileExists(t, r.on(pdb.ExtPath))
	})
	t.Run("pulled out while tags were swapped", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes many drives")
		}
		const staging = "PIONEER/.deadsync/"
		for _, tc := range []struct {
			again bool
			name  string
			new   bool
		}{
			{again: true, name: "before the new PDB"},
			{again: true, name: "after the new PDB", new: true},
			{name: "after the new PDB and nothing else to do", new: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.export()
				r.play()
				old := map[string][]byte{}
				for _, f := range []string{pdb.Path, pdb.ExtPath} {
					b, err := os.ReadFile(r.on(f))
					require.NoError(t, err)
					old[f] = b
				}
				require.NoError(t, os.Remove(filepath.Join(r.music, "House/one.wav")))
				r.export()
				require.NoError(t, os.Mkdir(r.on(staging), 0o755))
				require.NoError(t, os.Rename(r.on(pdb.ExtPath), r.on(staging+"exportExt.pdb")))
				require.NoError(t, os.WriteFile(r.on(staging+"exportExt.old"), old[pdb.ExtPath], 0o644))
				if !tc.new {
					require.NoError(t, os.Rename(r.on(pdb.Path), r.on(staging+"export.pdb")))
					require.NoError(t, os.WriteFile(r.on(pdb.Path), old[pdb.Path], 0o644))
				}
				code, _, stderr := output(t, "verify", r.drive)
				require.Equal(t, 1, code)
				require.Contains(t, stderr, "exportExt.pdb: is missing")
				if tc.again {
					r.change(`UPDATE tracks SET title = 'New'`)
				}
				r.export("-n")
				require.NoFileExists(t, r.on(pdb.ExtPath))
				r.export("-verify")
				require.Equal(t, []string{three}, r.tagged(r.numbered()))
				require.NoDirExists(t, r.on(staging))
			})
		}
	})
	t.Run("a swap that fails", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes a drive three times")
		}
		t.Parallel()
		r := newRig(t)
		r.export()
		r.play()
		old, err := os.ReadFile(r.on(pdb.Path))
		require.NoError(t, err)
		require.NoError(t, os.Remove(filepath.Join(r.music, "House/one.wav")))
		r.change(`UPDATE cues SET time_ms = time_ms + 1`)
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{OneLibrary: true, PDB: true})
		require.NoError(t, err)
		var once sync.Once
		require.Error(t, p.Run(t.Context(), func(int64, int64, string) {
			once.Do(func() {
				require.NoError(t, os.Remove(r.on(pdb.Path)))
				r.write(r.on(pdb.Path+"/in the way"), "mine")
			})
		}))
		require.NoFileExists(t, r.on(pdb.ExtPath))
		require.NoError(t, os.RemoveAll(r.on(pdb.Path)))
		require.NoError(t, os.WriteFile(r.on(pdb.Path), old, 0o644))
		r.export("-verify")
		require.Equal(t, []string{three}, r.tagged(r.numbered()))
	})
	t.Run("one of two copies", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		b, err := os.ReadFile(filepath.Join(r.music, "House/one.wav"))
		require.NoError(t, err)
		r.write(filepath.Join(r.music, "Copy/one.wav"), string(b))
		require.NoError(t, cdbtest.Sync(t.Context(), r.db, r.music))
		r.export()
		tables := r.tables()
		tables.Tables["myTag"].Rows = []onelib.Row{{"myTag_id": int64(77), "name": "Peak Time"}}
		for _, row := range tables.Tables["content"].Rows {
			tables.Tables["myTag_content"].Rows = append(tables.Tables["myTag_content"].Rows, onelib.Row{"content_id": row["content_id"], "myTag_id": int64(77)})
		}
		require.NoError(t, onelib.WriteFile(t.Context(), r.on(onelib.LibraryPath), tables))
		require.NoError(t, os.Remove(filepath.Join(r.music, "Copy/one.wav")))
		r.export()
		require.ElementsMatch(t, []string{one, two, three}, played(r.tables())["Peak Time"])
	})
	t.Run("another program's files after a stop", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.write(r.on(onelib.LibraryPath), "mine")
		r.write(r.on("Contents/Techno/three.wav"), "mine")
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{Force: true, OneLibrary: true, PDB: true})
		require.NoError(t, err)
		ctx, stop := context.WithCancel(t.Context())
		stop()
		require.ErrorIs(t, p.Run(ctx, nil), context.Canceled)
		code, _, stderr := output(t, "export", "-o", r.drive, r.music)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "a library that deadsync didn't write")
		require.NoError(t, os.Remove(r.on(onelib.LibraryPath)))
		code, _, stderr = output(t, "export", "-o", r.drive, r.music)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "1 files that deadsync didn't write")
		code, _, stderr = output(t, "export", "-o", r.drive, filepath.Join(r.music, "House"))
		require.Zero(t, code, stderr)
		b, err := os.ReadFile(r.on("Contents/Techno/three.wav"))
		require.NoError(t, err)
		require.Equal(t, "mine", string(b))
		r.export("-force", "-verify")
		require.Len(t, r.paths(), 3)
	})
	t.Run("after a stopped export", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		r.play()
		r.change(`UPDATE tracks SET title = 'New'`)
		require.NoError(t, cdbtest.Tracks(r.music, "New/a.wav"))
		require.NoError(t, cdbtest.Sync(t.Context(), r.db, r.music))
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{OneLibrary: true, PDB: true})
		require.NoError(t, err)
		ctx, stop := context.WithCancel(t.Context())
		require.ErrorIs(t, p.Run(ctx, func(int64, int64, string) { stop() }), context.Canceled)
		stop()
		whole, err := os.ReadFile(r.on(onelib.LibraryPath))
		require.NoError(t, err)
		code, _, stderr := output(t, "verify", r.drive)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "was never finished")
		r.write(r.on(onelib.LibraryPath), "noise")
		code, _, stderr = output(t, "export", "-o", r.drive, r.music)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "exportLibrary.db can't be read to keep")
		code, _, stderr = output(t, "export", "-format", "pdb", "-o", r.drive, r.music)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "exportLibrary.db can't be read, and")
		r.write(r.on(onelib.LibraryPath), string(whole))
		require.Contains(t, r.export("-verify"), "2 play histories")
	})
	t.Run("unless it can't be read", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		r.write(r.on(pdb.Path), "noise")
		r.change(`UPDATE tracks SET title = 'New'`)
		code, _, stderr := output(t, "export", "-o", r.drive, r.music)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "can't be read to keep its play histories")
		code, _, stderr = output(t, "export", "-force", "-o", r.drive, r.music)
		require.Zero(t, code)
		require.Contains(t, stderr, "My Tags in "+pdb.Path+" are lost")
	})
}

func TestRoom(t *testing.T) {
	const block, spare = 4096, 4 << 20
	t.Run("on a full drive", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes many drives")
		}
		for _, tc := range []struct {
			free int64
			gone bool
			name string
			want string
		}{
			{free: spare + 3<<20, name: "fits beside the old files"},
			{free: spare + 700<<10, gone: true, name: "fits in their place"},
			{free: spare, name: "too small", want: "is too small"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.export()
				require.NoError(t, os.RemoveAll(filepath.Join(r.music, "House")))
				require.NoError(t, cdbtest.Tracks(r.music, "New/a.wav", "New/b.wav"))
				require.NoError(t, cdbtest.Sync(t.Context(), r.db, r.music))
				p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{OneLibrary: true, PDB: true, Space: func(string) (int64, int64, error) { return tc.free, block, nil }})
				require.NoError(t, err)
				early := false
				err = p.Run(t.Context(), func(int64, int64, string) {
					require.DirExists(t, r.on("PIONEER/.deadsync"))
					if _, err := os.Stat(r.on("Contents/House/one.wav")); err != nil {
						early = true
					}
				})
				if tc.want != "" {
					require.ErrorContains(t, err, tc.want)
					require.Len(t, r.paths(), 3)
					return
				}
				require.NoError(t, err)
				require.Equal(t, tc.gone, early)
				require.Len(t, r.paths(), 3)
			})
		}
	})
	t.Run("forced but too small", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.write(r.on(onelib.LibraryPath), "mine")
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{Force: true, OneLibrary: true, PDB: true, Space: func(string) (int64, int64, error) { return 0, block, nil }})
		require.NoError(t, err)
		require.ErrorContains(t, p.Run(t.Context(), nil), "is too small")
		code, _, stderr := output(t, "export", "-o", r.drive, r.music)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "a library that deadsync didn't write")
	})
	t.Run("after a stop", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		require.NoError(t, cdbtest.Tracks(r.music, "House/two.wav", "House/one.wav"))
		full := drive.Options{OneLibrary: true, PDB: true, Space: func(string) (int64, int64, error) { return spare + 600<<10, block, nil }}
		for _, stopped := range []bool{true, false} {
			p, err := drive.NewPlan(t.Context(), r.drive, r.library(), full)
			require.NoError(t, err)
			ctx, stop := context.WithCancel(t.Context())
			if stopped {
				stop()
				require.ErrorIs(t, p.Run(ctx, nil), context.Canceled)
				continue
			}
			require.NoError(t, p.Run(ctx, nil))
			stop()
		}
		code, _, stderr := output(t, "verify", r.drive)
		require.Zero(t, code, stderr)
	})
}

func TestStop(t *testing.T) {
	const journal, receipt = "PIONEER/.deadsync/deadsync.db", "PIONEER/deadsync.db"
	t.Run("keeps the old library", func(t *testing.T) {
		if testing.Short() {
			t.Skip("writes a drive three times")
		}
		t.Parallel()
		r := newRig(t)
		r.export()
		before, err := os.ReadFile(r.on(onelib.LibraryPath))
		require.NoError(t, err)
		require.NoError(t, cdbtest.Tracks(r.music, "New/a.wav", "New/b.wav", "New/c.wav"))
		require.NoError(t, os.Remove(filepath.Join(r.music, "House/one.wav")))
		require.NoError(t, cdbtest.Sync(t.Context(), r.db, r.music))
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{OneLibrary: true, PDB: true})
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
		require.Len(t, r.paths(), 5)
	})
	t.Run("pulled out with half a file", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{OneLibrary: true, PDB: true})
		require.NoError(t, err)
		pulled := filepath.Join(t.TempDir(), filepath.Base(r.drive))
		var half []string
		require.NoError(t, p.Run(t.Context(), func(int64, int64, string) {
			if half != nil {
				return
			}
			require.NoError(t, os.CopyFS(pulled, os.DirFS(r.drive)))
			half, err = filepath.Glob(filepath.Join(pulled, "Contents/*/*.wav"))
			require.NoError(t, err)
			require.NotEmpty(t, half)
			for _, f := range half {
				require.NoError(t, os.Truncate(f, 10))
			}
		}))
		r.drive = pulled
		r.export()
		code, _, stderr := output(t, "verify", r.drive)
		require.Zero(t, code, stderr)
		require.Len(t, r.paths(), 3)
	})
	t.Run("writes the receipt last", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.export()
		before, err := os.ReadFile(r.on(receipt))
		require.NoError(t, err)
		r.change(`UPDATE cues SET time_ms = time_ms + 1`)
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{OneLibrary: true, PDB: true})
		require.NoError(t, err)
		calls := 0
		require.NoError(t, p.Run(t.Context(), func(int64, int64, string) {
			calls++
			now, err := os.ReadFile(r.on(receipt))
			require.NoError(t, err)
			require.Equal(t, before, now)
			require.FileExists(t, r.on(journal))
		}))
		require.NotZero(t, calls)
		after, err := os.ReadFile(r.on(receipt))
		require.NoError(t, err)
		require.NotEqual(t, before, after)
		require.NoFileExists(t, r.on(journal))
	})
	t.Run("pulled out of a full drive", func(t *testing.T) {
		if testing.Short() {
			t.Skip("exports many times")
		}
		t.Parallel()
		const block, free = 4096, 4<<20 + 700<<10
		r := newRig(t)
		r.export()
		require.NoError(t, os.RemoveAll(filepath.Join(r.music, "House")))
		require.NoError(t, cdbtest.Tracks(r.music, "New/a.wav", "New/b.wav"))
		require.NoError(t, cdbtest.Sync(t.Context(), r.db, r.music))
		p, err := drive.NewPlan(t.Context(), r.drive, r.library(), drive.Options{OneLibrary: true, PDB: true, Space: func(string) (int64, int64, error) { return free, block, nil }})
		require.NoError(t, err)
		pulled := filepath.Join(t.TempDir(), filepath.Base(r.drive))
		require.NoError(t, p.Run(t.Context(), func(done, total int64, _ string) {
			if _, err := os.Stat(pulled); err != nil && done == total {
				require.NoError(t, os.CopyFS(pulled, os.DirFS(r.drive)))
			}
		}))
		r.drive = pulled
		require.FileExists(t, r.on(journal))
		require.FileExists(t, r.on("Contents/New/a.wav"))
		require.NoFileExists(t, r.on("Contents/House/one.wav"))
		require.Contains(t, r.export(), "0 to move, 0 to remove")
		code, _, stderr := output(t, "verify", r.drive)
		require.Zero(t, code, stderr)
		require.Len(t, r.paths(), 3)
	})
	t.Run("pulled out before the receipt", func(t *testing.T) {
		if testing.Short() {
			t.Skip("exports many times")
		}
		t.Parallel()
		r := newRig(t)
		r.export()
		before, err := os.ReadFile(r.on(receipt))
		require.NoError(t, err)
		require.NoError(t, os.Remove(filepath.Join(r.music, "House/one.wav")))
		require.NoError(t, cdbtest.Tracks(r.music, "New/a.wav"))
		require.NoError(t, cdbtest.Sync(t.Context(), r.db, r.music))
		r.export()
		old := filepath.Join(t.TempDir(), "old.db")
		r.write(old, string(before))
		db, err := sql.Open("sqlite", r.on(receipt))
		require.NoError(t, err)
		_, err = db.Exec(`ATTACH ? AS old; INSERT INTO files SELECT path, 0, '', '', -1 FROM old.files WHERE path NOT IN (SELECT path FROM main.files)`, old)
		require.NoError(t, errors.CombineErrors(err, db.Close()))
		require.NoError(t, os.Mkdir(r.on(filepath.Dir(journal)), 0o755))
		require.NoError(t, os.Rename(r.on(receipt), r.on(journal)))
		r.write(r.on(receipt), string(before))
		code, _, stderr := output(t, "verify", r.drive)
		require.Zero(t, code, stderr)
		require.Contains(t, r.export(), "0 files to write (0 B), 0 to move, 0 to remove")
		require.NoDirExists(t, r.on(filepath.Dir(journal)))
		require.Contains(t, r.export("-verify"), "0 files to write (0 B), 0 to move, 0 to remove")
		require.Len(t, r.paths(), 3)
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
