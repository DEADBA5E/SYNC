package drive

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"

	"github.com/DEADBA5E/CDB/onelib"
	"github.com/cockroachdb/errors"

	"github.com/DEADBA5E/SYNC/internal/library"
	"github.com/DEADBA5E/SYNC/pdb"
)

// ! Kept counts what players and rekordbox added to the databases that an export replaces.
type Kept struct {
	Histories int
	Lost      []string
	Plays     int
	Tags      int
}

// ! A keeper carries play histories and My Tags over to the databases that replace a drive's, where tracks
// ! have other ids.
type keeper struct {
	kept       Kept
	lists      map[string]bool
	paths      map[string]int64
	plays      map[string]bool
	renumbered map[int64]int64
	sizes      map[named]int64
	tables     map[string]map[string][]onelib.Row
	tags       []byte
}

type named struct {
	name string
	size int64
}

func newKeeper(t onelib.Tables) *keeper {
	k := &keeper{lists: map[string]bool{}, paths: map[string]int64{}, plays: map[string]bool{}, sizes: map[named]int64{}, tables: map[string]map[string][]onelib.Row{}}
	for _, r := range t.Tables["content"].Rows {
		id := integer(r["content_id"])
		file, _ := r["path"].(string)
		k.paths[library.Fold(file)] = id
		at := named{name: library.Fold(path.Base(file)), size: integer(r["fileSize"])}
		if _, twice := k.sizes[at]; twice {
			id = 0
		}
		k.sizes[at] = id
	}
	return k
}

// ! ids maps the tracks of an old database to the new ones. A track that isn't where it was is known by its name and
// ! size, unless it is a copy of one that is.
func (k *keeper) ids(old onelib.Tables) map[int64]int64 {
	out, taken := map[int64]int64{}, map[int64]bool{}
	content := rows(old, "content")
	for _, r := range content {
		file, _ := r["path"].(string)
		if id, ok := k.paths[library.Fold(file)]; ok {
			out[integer(r["content_id"])], taken[id] = id, true
		}
	}
	for _, r := range content {
		file, _ := r["path"].(string)
		id := k.sizes[named{name: library.Fold(path.Base(file)), size: integer(r["fileSize"])}]
		if _, found := out[integer(r["content_id"])]; !found && id != 0 && !taken[id] {
			out[integer(r["content_id"])], taken[id] = id, true
		}
	}
	return out
}

// ! read takes what is worth keeping from a database that is about to be replaced.
func (k *keeper) read(ctx context.Context, root, db string) error {
	old, err := tables(ctx, local(root, db), db)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	ids := k.ids(old)
	out := map[string][]onelib.Row{}
	left, all := map[int64]int64{}, map[int64]bool{}
	names, order := map[int64]string{}, map[int64]string{}
	for _, r := range rows(old, "history") {
		names[integer(r["history_id"])], _ = r["name"].(string)
	}
	entries := slices.Clone(rows(old, "history_content"))
	slices.SortStableFunc(entries, func(a, b onelib.Row) int { return cmp.Compare(integer(a["sequenceNo"]), integer(b["sequenceNo"])) })
	for _, r := range entries {
		list := integer(r["history_id"])
		all[list] = true
		id, ok := ids[integer(r["content_id"])]
		if !ok {
			k.plays[fmt.Sprint(names[list], r["sequenceNo"])] = true
			continue
		}
		left[list]++
		order[list] += fmt.Sprint(id, " ")
		out["history_content"] = append(out["history_content"], with(r, onelib.Row{"content_id": id, "sequenceNo": left[list]}))
	}
	for _, r := range rows(old, "history") {
		if list := integer(r["history_id"]); all[list] && left[list] == 0 {
			continue
		}
		out["history"] = append(out["history"], r)
	}
	// ! a drive from rekordbox has the same histories in both databases
	for list, tracks := range order {
		k.lists[names[list]+" "+tracks] = true
	}
	k.kept.Histories, k.kept.Plays = len(k.lists), len(k.plays)
	for _, r := range rows(old, "myTag_content") {
		if id, ok := ids[integer(r["content_id"])]; ok {
			out["myTag_content"] = append(out["myTag_content"], with(r, onelib.Row{"content_id": id}))
		}
	}
	out["myTag"] = rows(old, "myTag")
	k.kept.Tags = max(k.kept.Tags, len(out["myTag"]))
	for _, r := range rows(old, "property") {
		out["property"] = []onelib.Row{{"myTagMasterDBID": r["myTagMasterDBID"]}}
	}
	k.tables[db] = out
	if db == pdb.Path {
		k.renumbered = ids
	}
	return nil
}

// ! strayTags finds the My Tags that belong to the export.pdb on a drive that was pulled out while both were replaced.
// ! The new export.pdb is only gone from the staging folder once it is in place.
func strayTags(root string) string {
	there := func(file string) bool {
		_, err := os.Stat(local(root, file))
		return err == nil
	}
	file := stagingPath + "/" + path.Base(pdb.ExtPath)
	if there(stagingPath + "/" + path.Base(pdb.Path)) {
		file = oldTagsPath
	}
	if there(pdb.ExtPath) || !there(file) {
		return ""
	}
	return file
}

// ! readTags takes the My Tags of an export.pdb that was read before.
func (k *keeper) readTags(root, file string) error {
	ext, err := os.ReadFile(local(root, file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if k.renumbered == nil {
		return errors.Newf("%s can't be read", pdb.Path)
	}
	tags, err := pdb.Retag(ext, k.renumbered)
	if err != nil {
		return err
	}
	k.tags = tags
	return nil
}

// ! add returns the tables of a new database with what was kept from the old one.
func (k *keeper) add(db string, t onelib.Tables) onelib.Tables {
	kept, ok := k.tables[db]
	if !ok {
		return t
	}
	out := onelib.Tables{Schema: t.Schema, Tables: maps.Clone(t.Tables)}
	for _, name := range []string{"history", "history_content", "myTag", "myTag_content"} {
		out.Tables[name] = &onelib.Table{Rows: kept[name]}
	}
	for _, p := range kept["property"] {
		table := &onelib.Table{}
		for _, r := range rows(t, "property") {
			table.Rows = append(table.Rows, with(r, p))
		}
		out.Tables["property"] = table
	}
	return out
}

func with(r, changes onelib.Row) onelib.Row {
	out := maps.Clone(r)
	maps.Copy(out, changes)
	return out
}

func rows(t onelib.Tables, name string) []onelib.Row {
	if table := t.Tables[name]; table != nil {
		return table.Rows
	}
	return nil
}

func integer(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case *int64:
		if n != nil {
			return *n
		}
	}
	return 0
}

func tables(ctx context.Context, file, name string) (onelib.Tables, error) {
	if name == pdb.Path {
		b, err := os.ReadFile(file)
		if err != nil {
			return onelib.Tables{}, err
		}
		return pdb.Read(b)
	}
	t, err := onelib.ReadFile(ctx, file)
	if err != nil {
		return onelib.Tables{}, err
	}
	for _, name := range []string{"content", "image"} {
		if t.Tables[name] == nil {
			return onelib.Tables{}, errors.Newf("no table %s", name)
		}
	}
	return t, nil
}

// ! keep reads the databases that this plan replaces or removes. One that can't be read has nothing to
// ! keep if a check found it damaged.
func (p *Plan) keep(ctx context.Context, force bool) error {
	expendable := func(db string) bool {
		e, listed := p.old.Files[db]
		return force || listed && e.damaged()
	}
	p.keeper = newKeeper(p.export.Tables)
	lose := func(file string, allowed bool, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !allowed {
			return errors.Newf("%s can't be read to keep its play histories and My Tags: %v; replace it with -force", file, err)
		}
		p.keeper.kept.Lost = append(p.keeper.kept.Lost, file)
		return nil
	}
	for _, db := range p.Publish {
		if err := p.keeper.read(ctx, p.root, db); err != nil {
			if err := lose(db, expendable(db), err); err != nil {
				return err
			}
		}
	}
	if slices.Contains(p.Publish, pdb.Path) {
		if err := p.keeper.readTags(p.root, cmp.Or(p.tags, pdb.ExtPath)); err != nil {
			if err := lose(pdb.ExtPath, expendable(pdb.Path) || expendable(pdb.ExtPath), err); err != nil {
				return err
			}
			p.Delete = append(p.Delete, pdb.ExtPath)
		}
	}
	return p.giveUp(ctx, force)
}

// ! giveUp makes sure that a database that isn't wanted any more has nothing in it that would be missed.
func (p *Plan) giveUp(ctx context.Context, force bool) error {
	for _, db := range []string{pdb.Path, onelib.LibraryPath} {
		if !slices.Contains(p.Delete, db) {
			continue
		}
		k := newKeeper(p.export.Tables)
		err := k.read(ctx, p.root, db)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tagged := k.kept.Tags > 0 || db == pdb.Path && slices.Contains(p.Delete, pdb.ExtPath)
		if err == nil && k.kept.Histories+k.kept.Plays == 0 && !tagged {
			continue
		}
		if err != nil && !force {
			return errors.Newf("%s can't be read, and play histories and My Tags in it would be lost: %v; remove it with -force", db, err)
		}
		if !force {
			return errors.Newf("%s has play histories or My Tags, which would be lost with it; write both databases, or remove it with -force", db)
		}
		p.keeper.kept.Lost = append(p.keeper.kept.Lost, db)
	}
	return nil
}

func (p Plan) Kept() Kept { return p.keeper.kept }
