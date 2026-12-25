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
	stagingPath = "PIONEER/.deadsync"
)

type Options struct {
	Force      bool
	OneLibrary bool
	PDB        bool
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
	key     string
	old     manifest
	root    string
}

func (p Plan) Empty() bool { return len(p.Copy)+len(p.Delete)+len(p.Moves)+len(p.Publish) == 0 }

func (p Plan) Bytes() (n int64) {
	for _, f := range p.Copy {
		n += f.Size
	}
	return n
}

func NewPlan(ctx context.Context, root string, e library.Export, o Options) (Plan, error) {
	p := Plan{export: e, root: root}
	old, found, err := readManifest(root)
	if err != nil {
		if !o.Force {
			return Plan{}, errors.Newf("%v; start over with -force", err)
		}
		old = manifest{Files: map[string]entry{}, Version: manifestVersion}
	}
	p.old = old
	onDrive, err := list(ctx, root)
	if err != nil {
		return Plan{}, err
	}
	if !found {
		for _, db := range databases {
			if _, ok := onDrive[library.Fold(db)]; ok && !o.Force {
				return Plan{}, errors.Newf("%s has a library that deadsync didn't write; replace it with -force", root)
			}
		}
	}
	known, wanted := old.folded(), map[string]bool{}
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
		case there && !listed:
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
	for f := range old.Files {
		if id := library.Fold(f); !wanted[id] {
			p.Delete = append(p.Delete, f)
		}
	}
	for _, db := range databases {
		if _, there := onDrive[library.Fold(db)]; there && !wanted[library.Fold(db)] && !slices.Contains(p.Delete, db) {
			p.Delete = append(p.Delete, db)
		}
	}
	p.move(onDrive)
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
		if _, there := onDrive[id]; !there || p.old.Files[db.path].Key != p.key {
			p.Publish = append(p.Publish, db.path)
		}
	}
	return nil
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
	for _, f := range p.Delete {
		out = append(out, "- "+f)
	}
	return out
}
