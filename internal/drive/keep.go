package drive

import (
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
	kept   Kept
	lists  map[string]bool
	paths  map[string]int64
	plays  map[string]bool
	sizes  map[named]int64
	tables map[string]map[string][]onelib.Row
	tags   []byte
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

// ! ids maps the tracks of an old database to the new ones. A track that isn't where it was is known by its name and size.
func (k *keeper) ids(old onelib.Tables) map[int64]int64 {
	out := map[int64]int64{}
	for _, r := range old.Tables["content"].Rows {
		file, _ := r["path"].(string)
		id, ok := k.paths[library.Fold(file)]
		if !ok {
			id = k.sizes[named{name: library.Fold(path.Base(file)), size: integer(r["fileSize"])}]
		}
		if id != 0 {
			out[integer(r["content_id"])] = id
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
	for _, r := range rows(old, "history_content") {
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
	if db != pdb.Path {
		return nil
	}
	ext, err := os.ReadFile(local(root, pdb.ExtPath))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	k.tags, err = pdb.Retag(ext, ids)
	return err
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

// ! keep reads the databases that this plan replaces. One that can't be read has nothing to keep if the last
// ! export didn't finish it, or a check found it damaged.
func (p *Plan) keep(ctx context.Context, force bool) error {
	p.keeper = newKeeper(p.export.Tables)
	for _, db := range p.Publish {
		err := p.keeper.read(ctx, p.root, db)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !force && p.old.Files[db].Key != "" {
			return errors.Newf("%s can't be read to keep its play histories: %v; replace it with -force", db, err)
		}
		p.keeper.kept.Lost = append(p.keeper.kept.Lost, db)
	}
	if p.keeper.tags == nil && slices.Contains(p.Publish, pdb.Path) && exists(local(p.root, pdb.ExtPath)) {
		p.Delete = append(p.Delete, pdb.ExtPath)
	}
	return nil
}

func (p Plan) Kept() Kept { return p.keeper.kept }

func exists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}
