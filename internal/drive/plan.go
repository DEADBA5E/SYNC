package drive

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DEADBA5E/CDB/onelib"
	"github.com/cockroachdb/errors"

	"github.com/DEADBA5E/SYNC/internal/library"
	"github.com/DEADBA5E/SYNC/pdb"
)

const (
	contents    = "Contents"
	oldTagsPath = stagingPath + "/exportExt.old"
	stagingPath = "PIONEER/.deadsync"
)

// ! Space says how many bytes are free on the drive that a folder is on, and in what steps files use them.
type Space func(root string) (free, block int64, err error)

// ! Options choose what a plan does. A thorough one looks at every file on the drive instead of trusting
// ! the list that the last export left there. Space replaces what the system says.
type Options struct {
	Force      bool
	OneLibrary bool
	PDB        bool
	Space      Space
	Thorough   bool
}

type Move struct {
	File library.File
	From string
}

// ! A Plan is the difference between a drive and what it should hold.
type Plan struct {
	Copy    []library.File
	Delete  []string
	Moves   []Move
	Publish []string
	Same    int
	export  library.Export
	keeper  *keeper
	key     string
	old     manifest
	onDrive map[string]int64
	root    string
	space   Space
	tags    string
}

func (p Plan) Empty() bool { return len(p.Copy)+len(p.Delete)+len(p.Moves)+len(p.Publish) == 0 }

func (p Plan) Bytes() (n int64) {
	for _, f := range p.Copy {
		n += f.Size
	}
	return n
}

func NewPlan(ctx context.Context, root string, e library.Export, o Options) (Plan, error) {
	p := Plan{export: e, root: root, space: space}
	if o.Space != nil {
		p.space = o.Space
	}
	old, found, err := readManifest(ctx, root)
	if ctx.Err() != nil {
		return Plan{}, ctx.Err()
	}
	if err != nil {
		if !o.Force {
			return Plan{}, errors.Newf("%v; start over with -force", err)
		}
		old = manifest{Files: map[string]entry{}, Version: manifestVersion}
	}
	p.old = old
	known := old.folded()
	var onDrive map[string]int64
	if found && !o.Force && !o.Thorough && !unfinished(root) {
		onDrive, err = p.trust(ctx, known)
	} else {
		onDrive, err = list(ctx, root)
	}
	if err != nil {
		return Plan{}, err
	}
	if p.tags = strayTags(root); p.tags != "" {
		onDrive[library.Fold(pdb.ExtPath)] = onDrive[library.Fold(p.tags)]
	}
	p.onDrive = onDrive
	for _, db := range databases {
		_, there := onDrive[library.Fold(db)]
		was, listed := old.Files[db]
		// ! the My Tags of a library that was replaced stay as they were, so they aren't in the receipt
		ours := listed && !was.Foreign || found && db == pdb.ExtPath
		if there && !ours && !o.Force {
			return Plan{}, errors.Newf("%s has a library that deadsync didn't write; replace it with -force", root)
		}
	}
	wanted := map[string]bool{}
	var foreign []string
	for _, f := range e.Files {
		id := library.Fold(f.Path)
		wanted[id] = true
		size, there := onDrive[id]
		was, listed := old.Files[known[id]]
		switch {
		case there && listed && was.Key == f.Key && was.Size == size:
			p.Same++
			continue
		case there && (!listed || was.Foreign):
			foreign = append(foreign, f.Path)
		}
		p.Copy = append(p.Copy, f)
	}
	if len(foreign) > 0 && !o.Force {
		return Plan{}, errors.Newf("%s has %d files that deadsync didn't write where it needs to, such as %s; replace them with -force", root, len(foreign), foreign[0])
	}
	if err := p.databases(onDrive, wanted, o); err != nil {
		return Plan{}, err
	}
	for f, e := range old.Files {
		if id := library.Fold(f); !wanted[id] && !e.Foreign {
			p.Delete = append(p.Delete, f)
		}
	}
	for _, db := range databases {
		if _, there := onDrive[library.Fold(db)]; there && !wanted[library.Fold(db)] && !slices.Contains(p.Delete, db) {
			p.Delete = append(p.Delete, db)
		}
	}
	p.move(onDrive)
	if err := p.keep(ctx, o.Force); err != nil {
		return Plan{}, err
	}
	slices.Sort(p.Delete)
	slices.SortStableFunc(p.Copy, func(a, b library.File) int { return strings.Compare(a.Path, b.Path) })
	return p, nil
}

func (p *Plan) databases(onDrive map[string]int64, wanted map[string]bool, o Options) error {
	var err error
	if p.key, err = p.export.Key(); err != nil {
		return err
	}
	for _, db := range []struct {
		path string
		want bool
	}{{path: pdb.Path, want: o.PDB}, {path: onelib.LibraryPath, want: o.OneLibrary}} {
		if !db.want {
			continue
		}
		id := library.Fold(db.path)
		wanted[id] = true
		_, there := onDrive[id]
		if db.path == pdb.Path {
			tags, listed := p.old.Files[pdb.ExtPath]
			_, tagged := onDrive[library.Fold(pdb.ExtPath)]
			there = there && !(tagged && listed && tags.damaged())
		}
		if !there || p.old.Files[db.path].Key != p.key {
			p.Publish = append(p.Publish, db.path)
		}
	}
	if _, there := onDrive[library.Fold(pdb.ExtPath)]; there && o.PDB {
		wanted[library.Fold(pdb.ExtPath)] = true
	}
	return nil
}

func unfinished(root string) bool {
	_, err := os.Stat(local(root, stagingPath))
	return !errors.Is(err, fs.ErrNotExist)
}

// ! trust takes the last export's word for the files that stay as they are, and only looks at the others. On a
// ! slow drive with a big library, looking at every file takes longer than the rest of an export.
func (p Plan) trust(ctx context.Context, known map[string]string) (map[string]int64, error) {
	out := map[string]int64{}
	look := slices.Clone(databases)
	keep := map[string]bool{}
	for _, f := range p.export.Files {
		id := library.Fold(f.Path)
		if was := p.old.Files[known[id]]; was.Key == f.Key {
			out[id], keep[id] = was.Size, true
		} else {
			look = append(look, f.Path)
		}
	}
	for id, f := range known {
		if !keep[id] {
			look = append(look, f)
		}
	}
	for _, f := range look {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		st, err := os.Stat(local(p.root, f))
		if err == nil {
			out[library.Fold(f)] = st.Size()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Wrap(err, "drive")
		}
	}
	return out, nil
}

// ! move finds the copies that are already on the drive under the name they had before their folder was renamed.
func (p *Plan) move(onDrive map[string]int64) {
	type id struct{ base, key string }
	spare := map[id]string{}
	for _, f := range p.Delete {
		e := p.old.Files[f]
		if size, there := onDrive[library.Fold(f)]; there && size == e.Size && e.Key != "" && strings.HasPrefix(f, contents+"/") {
			spare[id{base: path.Base(f), key: e.Key}] = f
		}
	}
	moved := map[string]bool{}
	p.Copy = slices.DeleteFunc(p.Copy, func(f library.File) bool {
		at := id{base: path.Base(f.Path), key: f.Key}
		from, ok := spare[at]
		if ok {
			delete(spare, at)
			p.Moves = append(p.Moves, Move{File: f, From: from})
			moved[from] = true
		}
		return ok
	})
	p.Delete = slices.DeleteFunc(p.Delete, func(f string) bool { return moved[f] })
}

func list(ctx context.Context, root string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, top := range []string{contents, "PIONEER"} {
		err := filepath.WalkDir(local(root, top), func(file string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil || d.IsDir() {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			out[library.Fold(filepath.ToSlash(rel))] = info.Size()
			return nil
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.Wrap(err, "drive")
		}
	}
	return out, nil
}

// ! List describes every change, for -n.
func (p Plan) List() []string {
	var out []string
	for _, f := range p.Copy {
		sign := "+ "
		if _, ok := p.old.Files[f.Path]; ok {
			sign = "~ "
		}
		out = append(out, sign+f.Path)
	}
	for _, m := range p.Moves {
		out = append(out, "> "+m.From+" -> "+m.File.Path)
	}
	for _, f := range p.Publish {
		out = append(out, "~ "+f)
	}
	if p.keeper.tags != nil {
		out = append(out, "~ "+pdb.ExtPath)
	}
	for _, f := range p.Delete {
		out = append(out, "- "+f)
	}
	return out
}
