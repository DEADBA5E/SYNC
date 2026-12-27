package library

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"path"
	"slices"

	cdb "github.com/DEADBA5E/CDB"
	"github.com/DEADBA5E/CDB/anlz"
	"github.com/DEADBA5E/CDB/onelib"
	"github.com/DEADBA5E/CDB/source"
	"github.com/cockroachdb/errors"
)

const (
	analysedBits    = 41
	analysisVersion = "2"
	artworkVersion  = "1"
	contentLink     = 788224
	coverFolders    = 256
	coverNumbers    = 1 << 24
	databaseVersion = "3"
)

// ! A File belongs on the drive. Key changes when its content does. It is copied from Source, or made by
// ! Make when Source is empty, and then Size is an estimate.
type File struct {
	Key    string
	Make   func(ctx context.Context) ([]byte, error)
	Path   string
	Size   int64
	Source string
}

// ! An Export is what a drive should hold: files, and the tables of the databases that point at them.
type Export struct {
	Files      []File
	Missing    []string
	Tables     onelib.Tables
	Tracks     int
	Unanalyzed int
}

type loader struct {
	analyses map[string]cdb.Analysis
	covers   map[string]string
	cues     map[string][]cdb.Cue
	db       *sql.DB
	export   Export
	files    map[string][]analysisFile
	names    *namer
	pictures map[string][]File
	rows     map[string][]cdb.CatalogTrack
	src      source.Source
}

type analysisFile struct {
	kind string
	sha  string
	size int64
}

// ! Load works out what a drive should hold without reading waveforms or pictures, which are most of a library.
func Load(ctx context.Context, db *sql.DB, src source.Source, name string) (Export, error) {
	l := &loader{
		analyses: map[string]cdb.Analysis{}, covers: map[string]string{}, cues: map[string][]cdb.Cue{}, db: db, files: map[string][]analysisFile{}, names: newNamer(), pictures: map[string][]File{}, rows: map[string][]cdb.CatalogTrack{}, src: src,
	}
	out, err := l.load(ctx, name)
	return out, errors.Wrap(err, "library")
}

func (l *loader) load(ctx context.Context, name string) (Export, error) {
	q := cdb.New(l.db)
	tracks, err := q.ListTracks(ctx)
	if err != nil {
		return Export{}, err
	}
	rows, err := q.ListCatalogTracks(ctx)
	if err != nil {
		return Export{}, err
	}
	for _, r := range rows {
		l.rows[r.TrackUuid] = append(l.rows[r.TrackUuid], r)
	}
	if err := l.index(ctx, q); err != nil {
		return Export{}, err
	}
	catalog := cdb.Catalog{Kind: "drive", Name: &name, Uuid: cdb.NewUUID()}
	lib := cdb.Library{Catalogs: []cdb.Catalog{catalog}}
	if lib.Artists, err = q.ListArtists(ctx); err != nil {
		return Export{}, err
	}
	if lib.Albums, err = q.ListAlbums(ctx); err != nil {
		return Export{}, err
	}
	slices.SortFunc(tracks, func(a, b cdb.Track) int { return cmp.Compare(a.Uuid, b.Uuid) })
	exported := map[string]bool{}
	for _, t := range tracks {
		file, rel, size, ok := l.src.Audio(t, l.rows[t.Uuid])
		if !l.src.Asked(rel) {
			continue
		}
		if !ok {
			l.export.Missing = append(l.export.Missing, rel)
			continue
		}
		exported[t.Uuid] = true
		t.FilePath = new(l.names.name(rel))
		t.FileName, t.FileSize = new(path.Base(*t.FilePath)), new(size.Size())
		l.export.Files = append(l.export.Files, File{Key: fmt.Sprintf("%d:%d", size.Size(), size.ModTime().UnixNano()), Path: *t.FilePath, Size: size.Size(), Source: file})
		analysis := l.analyses[t.Uuid]
		if analysis.Uuid != "" {
			lib.Analyses = append(lib.Analyses, analysis)
		}
		if len(l.files[analysis.Uuid]) > 0 {
			lib.AnalysisFiles = append(lib.AnalysisFiles, l.analysis(analysis.Uuid, "/"+*t.FilePath)...)
		} else {
			l.export.Unanalyzed++
		}
		if cover := l.covers[t.Uuid]; cover != "" {
			l.export.Files = append(l.export.Files, l.pictures[cover]...)
			delete(l.pictures, cover)
			lib.ArtworkFiles = append(lib.ArtworkFiles, cdb.ArtworkFile{Path: &cover, TrackUuid: t.Uuid})
		}
		lib.CatalogTracks = append(lib.CatalogTracks, cdb.CatalogTrack{CatalogUuid: catalog.Uuid, TrackUuid: t.Uuid, Uuid: t.Uuid})
		lib.Tracks = append(lib.Tracks, t)
	}
	if lib.CatalogPlaylists, lib.CatalogPlaylistTracks, err = l.playlists(ctx, q, catalog.Uuid, rows, exported); err != nil {
		return Export{}, err
	}
	if l.export.Tables, _, err = onelib.FromCDB(lib, catalog.Uuid); err != nil {
		return Export{}, err
	}
	l.identify()
	l.export.Tracks = len(lib.Tracks)
	return l.export, nil
}

func (l *loader) index(ctx context.Context, q *cdb.Queries) error {
	analyses, err := q.ListAnalyses(ctx)
	if err != nil {
		return err
	}
	for _, a := range analyses {
		if a.Selected == 1 {
			l.analyses[a.TrackUuid] = a
		}
	}
	cues, err := q.ListCues(ctx)
	if err != nil {
		return err
	}
	for _, c := range cues {
		l.cues[c.AnalysisUuid] = append(l.cues[c.AnalysisUuid], c)
	}
	files, err := l.db.QueryContext(ctx, `SELECT f.analysis_uuid, f.kind, coalesce(f.sha256, ''), length(f.data), CASE WHEN coalesce(f.sha256, '') = '' THEN f.data END, v.entries FROM analysis_files f LEFT JOIN vbr_info v ON v.analysis_uuid = f.analysis_uuid AND f.kind = 'DAT' WHERE length(f.data) > 0 ORDER BY f.analysis_uuid, f.kind`)
	if err != nil {
		return err
	}
	defer files.Close()
	for files.Next() {
		var analysis string
		var f analysisFile
		var unsummed, vbr sql.RawBytes
		if err := files.Scan(&analysis, &f.kind, &f.sha, &f.size, &unsummed, &vbr); err != nil {
			return err
		}
		if f.sha == "" {
			f.sha = digest(string(unsummed))
		}
		if len(vbr) > 0 {
			f.sha = digest(f.sha, string(vbr))
		}
		if slices.Contains(anlz.Exts, f.kind) {
			l.files[analysis] = append(l.files[analysis], f)
		}
	}
	if err := files.Err(); err != nil {
		return err
	}
	return l.artwork(ctx)
}

func (l *loader) analysis(uuid, audio string) []cdb.AnalysisFile {
	var out []cdb.AnalysisFile
	cues := make([]anlz.Cue, len(l.cues[uuid]))
	for i, c := range l.cues[uuid] {
		cues[i] = anlz.FromCDB(c)
	}
	base := l.names.analysis(anlz.Dir(audio))
	for _, f := range l.files[uuid] {
		p := base + "." + f.kind
		l.export.Files = append(l.export.Files, File{
			Key:  digest(analysisVersion, uuid, f.kind, f.sha, audio, fmt.Sprint(cues)),
			Make: func(ctx context.Context) ([]byte, error) { return l.makeAnalysis(ctx, uuid, f.kind, audio, cues) },
			Path: p, Size: f.size,
		})
		out = append(out, cdb.AnalysisFile{AnalysisUuid: uuid, Kind: f.kind, Path: &p})
	}
	return out
}

func (l *loader) makeAnalysis(ctx context.Context, uuid, kind, audio string, cues []anlz.Cue) ([]byte, error) {
	var data, vbr []byte
	if err := l.db.QueryRowContext(ctx, `SELECT f.data, v.entries FROM analysis_files f LEFT JOIN vbr_info v ON v.analysis_uuid = f.analysis_uuid WHERE f.analysis_uuid = ? AND f.kind = ?`, uuid, kind).Scan(&data, &vbr); err != nil {
		return nil, errors.Wrapf(err, "analysis of %s", audio)
	}
	b, err := anlz.Rewrite(data, kind, audio, cues, vbr)
	return b, errors.Wrapf(err, "analysis of %s", audio)
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func (l *loader) playlists(ctx context.Context, q *cdb.Queries, catalog string, rows []cdb.CatalogTrack, exported map[string]bool) ([]cdb.CatalogPlaylist, []cdb.CatalogPlaylistTrack, error) {
	lists, err := q.ListCatalogPlaylists(ctx)
	if err != nil {
		return nil, nil, err
	}
	entries, err := q.ListCatalogPlaylistTracks(ctx)
	if err != nil {
		return nil, nil, err
	}
	track := map[string]string{}
	for _, r := range rows {
		track[r.Uuid] = r.TrackUuid
	}
	slices.SortStableFunc(entries, func(a, b cdb.CatalogPlaylistTrack) int {
		return cmp.Or(cmp.Compare(a.PlaylistUuid, b.PlaylistUuid), cmp.Compare(a.Position, b.Position))
	})
	size := map[string]int64{}
	var kept []cdb.CatalogPlaylistTrack
	for _, e := range entries {
		if t := track[e.CatalogTrackUuid]; exported[t] {
			size[e.PlaylistUuid]++
			kept = append(kept, cdb.CatalogPlaylistTrack{CatalogTrackUuid: t, CatalogUuid: catalog, PlaylistUuid: e.PlaylistUuid, Position: size[e.PlaylistUuid]})
		}
	}
	slices.SortStableFunc(lists, func(a, b cdb.CatalogPlaylist) int {
		return cmp.Or(cmp.Compare(a.CatalogUuid, b.CatalogUuid), cmp.Compare(a.Position, b.Position), cmp.Compare(a.Name, b.Name))
	})
	if !l.src.Asked("") {
		lists = source.Used(lists, size)
	}
	count := map[string]int64{}
	for i := range lists {
		parent := ""
		if lists[i].ParentUuid != nil {
			parent = *lists[i].ParentUuid
		}
		lists[i].CatalogUuid, lists[i].Position = catalog, count[parent]
		count[parent]++
	}
	return lists, kept, nil
}

// ! identify gives each track the ids that players remember it by, which must differ between tracks, also
// ! those on other drives.
func (l *loader) identify() {
	for _, r := range l.export.Tables.Tables["content"].Rows {
		h := fnv.New64a()
		_, _ = fmt.Fprint(h, r["path"], r["fileSize"])
		sum := h.Sum64()
		r["analysedBits"], r["contentLink"] = int64(analysedBits), int64(contentLink)
		r["masterContentId"], r["masterDbId"] = int64(uint32(sum)>>1), int64(uint32(sum>>32)>>1)
	}
}

// ! Key changes when the databases made from these tables would, except for the day they are made. A change to how they
// ! are written needs a new databaseVersion, so that drives get it too.
func (e Export) Key() (string, error) {
	h := sha256.New()
	h.Write([]byte(databaseVersion))
	enc := json.NewEncoder(h)
	for _, name := range slices.Sorted(maps.Keys(e.Tables.Tables)) {
		for _, r := range e.Tables.Tables[name].Rows {
			if name == "property" {
				r = onelib.Row{"deviceName": r["deviceName"]}
			}
			if err := enc.Encode([]any{name, r}); err != nil {
				return "", errors.Wrap(err, "library")
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}
