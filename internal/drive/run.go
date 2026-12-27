package drive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/DEADBA5E/CDB/onelib"
	"github.com/cockroachdb/errors"
	"golang.org/x/sync/errgroup"

	"github.com/DEADBA5E/SYNC/internal/library"
	"github.com/DEADBA5E/SYNC/pdb"
)

const (
	blockSize  = 1 << 20
	checkpoint = 15 * time.Second
	workers    = 4
)

type Progress func(done, total int64, file string)

type runner struct {
	done     int64
	known    map[string]string
	made     map[string][]byte
	manifest manifest
	mu       sync.Mutex
	plan     Plan
	progress Progress
	saved    time.Time
	swapping bool
	total    int64
}

// ! Run brings the drive up to date. The databases go last, so until then the drive keeps its old library,
// ! and a stopped run picks up where it was. The staging folder is there for as long as the receipt may be wrong
// ! about what is on the drive, so a plan doesn't trust the receipt of a drive that was pulled out.
func (p Plan) Run(ctx context.Context, progress Progress) error {
	if p.tags != "" {
		if err := errors.CombineErrors(os.Rename(local(p.root, p.tags), local(p.root, pdb.ExtPath)), syncDrive(p.root)); err != nil {
			return errors.Wrap(err, "drive")
		}
	}
	if p.Empty() {
		if !maps.Equal(p.old.Files, p.old.receipt) {
			if err := errors.CombineErrors(p.old.write(ctx, p.root), syncDrive(p.root)); err != nil {
				return errors.Wrap(err, "drive")
			}
		}
		return errors.Wrap(os.RemoveAll(local(p.root, stagingPath)), "drive")
	}
	r := &runner{known: p.old.folded(), manifest: manifest{Files: maps.Clone(p.old.Files), Version: manifestVersion, receipt: p.old.receipt}, plan: p, progress: progress, saved: time.Now(), total: p.Bytes()}
	maps.DeleteFunc(r.manifest.Files, func(_ string, e entry) bool { return e.Foreign })
	if err := r.build(ctx); err != nil {
		return err
	}
	if err := sweep(p.root); err != nil {
		return err
	}
	if err := errors.CombineErrors(makeDir(local(p.root, stagingPath)), syncDrive(p.root)); err != nil {
		return errors.Wrap(err, "drive")
	}
	err := r.apply(ctx)
	if saving := errors.CombineErrors(r.save(ctx, r.manifest.write), syncDrive(p.root)); saving != nil {
		return errors.CombineErrors(err, saving)
	}
	if r.swapping {
		return err
	}
	return errors.CombineErrors(err, errors.Wrap(os.RemoveAll(local(p.root, stagingPath)), "drive"))
}

func (r *runner) apply(ctx context.Context) error {
	p := r.plan
	if err := r.makeRoom(); err != nil {
		return err
	}
	for _, f := range p.Copy {
		r.expect(f.Path)
	}
	for _, m := range p.Moves {
		r.expect(m.File.Path)
	}
	for _, db := range p.Publish {
		was := p.old.Files[db]
		r.expect(db)
		r.manifest.Files[db] = entry{Foreign: r.manifest.Files[db].Foreign, SHA256: was.SHA256, Size: was.Size}
	}
	if err := r.manifest.note(ctx, p.root); err != nil {
		return err
	}
	if err := r.copyAll(ctx); err != nil {
		return err
	}
	if err := r.publish(ctx); err != nil {
		return err
	}
	for _, f := range p.Delete {
		if err := r.remove(f); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) expect(file string) {
	id := library.Fold(file)
	_, there := r.plan.onDrive[id]
	was, listed := r.plan.old.Files[r.known[id]]
	r.forget(file)
	r.manifest.Files[file] = entry{Foreign: there && (!listed || was.Foreign)}
}

func makeDir(dir string) error {
	err := os.Mkdir(dir, 0o755)
	if errors.Is(err, fs.ErrNotExist) && filepath.Dir(dir) != dir {
		if err := makeDir(filepath.Dir(dir)); err != nil {
			return err
		}
		err = os.Mkdir(dir, 0o755)
	}
	if err == nil {
		dropCompanion(dir)
		return nil
	}
	if st, serr := os.Stat(dir); serr == nil && st.IsDir() {
		return nil
	}
	return err
}

// ! sweep removes what a stopped export was writing, but not the folder or the journal.
func sweep(root string) error {
	left, err := os.ReadDir(local(root, stagingPath))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "drive")
	}
	for _, f := range left {
		if f.Name() == path.Base(journalPath) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(local(root, stagingPath), f.Name())); err != nil {
			return errors.Wrap(err, "drive")
		}
	}
	return nil
}

// ! forget drops the entry of a file whose name was spelled in other case.
func (r *runner) forget(file string) {
	if was, ok := r.known[library.Fold(file)]; ok {
		delete(r.manifest.Files, was)
	}
}

// ! save makes the drive hold what the manifest says before it says so.
func (r *runner) save(ctx context.Context, write func(context.Context, string) error) error {
	if err := syncDrive(r.plan.root); err != nil {
		return errors.Wrap(err, "drive")
	}
	r.saved = time.Now()
	return write(ctx, r.plan.root)
}

// ! makeRoom only gives up the old library's files first when the new ones don't fit beside them.
func (r *runner) makeRoom() error {
	free, block, err := r.plan.space(r.plan.root)
	if err != nil {
		return errors.Wrap(err, "drive")
	}
	if block == 0 {
		return nil
	}
	blocks := func(n int64) int64 { return (n + block - 1) / block * block }
	const spare = 4 << 20
	need := int64(spare) + r.folders()*block + 3*blocks(r.receipt())
	for _, f := range r.plan.Copy {
		need += blocks(f.Size)
	}
	for _, b := range r.made {
		need += blocks(int64(len(b)))
	}
	give := func(files []string) (n int64) {
		for _, f := range files {
			n += blocks(r.plan.onDrive[library.Fold(f)])
		}
		return n
	}
	gone, replaced := give(r.plan.Delete), give(paths(r.plan.Copy))
	if need <= free {
		return nil
	}
	if need > free+gone+replaced {
		return errors.Newf("%s is too small: %s more is needed", r.plan.root, Size(need-free-gone-replaced))
	}
	old := r.plan.Delete
	if need > free+gone {
		old = append(paths(r.plan.Copy), old...)
	}
	for _, f := range old {
		if err := r.remove(f); err != nil {
			return err
		}
	}
	return nil
}

// ! receipt is about how long the list of files gets.
func (r *runner) receipt() (n int64) {
	const line = 180
	for _, f := range r.plan.export.Files {
		n += int64(len(f.Path)) + line
	}
	return n
}

// ! folders counts the folders that have to be made, which take a block each.
func (r *runner) folders() int64 {
	there := map[string]bool{".": true}
	up := func(file string) (n int64) {
		for dir := path.Dir(file); !there[dir]; dir = path.Dir(dir) {
			there[dir] = true
			n++
		}
		return n
	}
	for f := range r.plan.onDrive {
		up(f)
	}
	var n int64
	for _, f := range r.plan.Copy {
		n += up(library.Fold(f.Path))
	}
	return n
}

func paths(files []library.File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

func (r *runner) copyAll(ctx context.Context) error {
	jobs := make(chan library.File)
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		defer close(jobs)
		for _, f := range r.plan.Copy {
			select {
			case jobs <- f:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	for i := range workers {
		g.Go(func() error {
			buf := make([]byte, blockSize)
			for f := range jobs {
				if err := r.copy(ctx, f, strconv.Itoa(i), buf); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return g.Wait()
}

func (r *runner) copy(ctx context.Context, f library.File, staging string, buf []byte) error {
	in, err := open(ctx, f)
	if err != nil {
		return errors.Wrapf(err, "%s", f.Path)
	}
	defer in.Close()
	copied := func(n int64) {
		if f.Source != "" {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.advance(n, f.Path)
		}
	}
	sum, n, err := r.place(ctx, in, f.Path, staging, buf, copied)
	if err != nil {
		return err
	}
	if f.Source != "" && n != f.Size {
		return errors.Newf("%s changed while it was copied; import it again", f.Source)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.manifest.Files[f.Path] = entry{Key: f.Key, SHA256: sum, Size: n}
	if f.Source == "" {
		r.advance(f.Size, f.Path)
	}
	if time.Since(r.saved) < checkpoint {
		return nil
	}
	return r.save(ctx, r.manifest.note)
}

func (r *runner) advance(n int64, file string) {
	r.done += n
	if r.progress != nil {
		r.progress(r.done, r.total, file)
	}
}

func open(ctx context.Context, f library.File) (io.ReadCloser, error) {
	if f.Source != "" {
		return os.Open(f.Source)
	}
	b, err := f.Make(ctx)
	return io.NopCloser(bytes.NewReader(b)), err
}

// ! place writes a new file where it belongs, since the receipt has it as unfinished and no database on the drive lists
// ! it yet. One that replaces another is written beside it and then swapped in, which takes nearly twice as long.
func (r *runner) place(ctx context.Context, in io.Reader, file, staging string, buf []byte, copied func(int64)) (sum string, n int64, err error) {
	dst := local(r.plan.root, file)
	if err := makeDir(filepath.Dir(dst)); err != nil {
		return "", 0, errors.Wrap(err, "drive")
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err == nil {
		sum, n, err = fill(ctx, in, out, file, buf, copied)
		if err != nil {
			return "", 0, errors.CombineErrors(err, os.Remove(dst))
		}
		return sum, n, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return "", 0, errors.Wrap(err, "drive")
	}
	sum, n, err = r.stage(ctx, in, file, staging, buf, copied)
	if err != nil {
		return "", 0, err
	}
	return sum, n, r.swap(file, staging)
}

func (r *runner) swap(file, staging string) error {
	dst := local(r.plan.root, file)
	if err := makeDir(filepath.Dir(dst)); err != nil {
		return errors.Wrap(err, "drive")
	}
	return errors.Wrap(os.Rename(local(r.plan.root, stagingPath+"/"+staging), dst), "drive")
}

func (r *runner) stage(ctx context.Context, in io.Reader, file, staging string, buf []byte, copied func(int64)) (sum string, n int64, err error) {
	tmp := local(r.plan.root, stagingPath+"/"+staging)
	if err := makeDir(filepath.Dir(tmp)); err != nil {
		return "", 0, errors.Wrap(err, "drive")
	}
	out, err := os.Create(tmp)
	if err != nil {
		return "", 0, errors.Wrap(err, "drive")
	}
	return fill(ctx, in, out, file, buf, copied)
}

func fill(ctx context.Context, in io.Reader, out *os.File, file string, buf []byte, copied func(int64)) (sum string, n int64, err error) {
	uncached(out)
	h := sha256.New()
	for err == nil {
		var got int
		if err = ctx.Err(); err != nil {
			break
		}
		got, err = io.ReadFull(in, buf)
		if got > 0 {
			h.Write(buf[:got])
			if _, werr := out.Write(buf[:got]); werr != nil {
				err = werr
			}
			n += int64(got)
			copied(int64(got))
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	if err := errors.CombineErrors(err, out.Close()); err != nil {
		return "", 0, errors.Wrapf(err, "%s", file)
	}
	dropCompanion(out.Name())
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ! build makes the databases before anything is written, so a library that has no valid database costs no time.
func (r *runner) build(ctx context.Context) error {
	r.made = map[string][]byte{}
	for _, db := range r.plan.Publish {
		b, err := build(ctx, db, r.plan.keeper.add(db, r.plan.export.Tables))
		if err != nil {
			return err
		}
		r.made[db] = b
	}
	if tags := r.plan.keeper.tags; tags != nil {
		r.made[pdb.ExtPath] = tags
	}
	return nil
}

// ! publish puts the databases beside the old ones first, so swapping them in takes no time.
func (r *runner) publish(ctx context.Context) error {
	staged := slices.Sorted(maps.Keys(r.made))
	entries := map[string]entry{}
	for _, db := range staged {
		sum, n, err := r.stage(ctx, bytes.NewReader(r.made[db]), db, path.Base(db), make([]byte, blockSize), func(int64) {})
		if err != nil {
			return err
		}
		entries[db] = entry{Key: r.plan.key, SHA256: sum, Size: n}
	}
	for _, m := range r.plan.Moves {
		dst := local(r.plan.root, m.File.Path)
		if err := makeDir(filepath.Dir(dst)); err != nil {
			return errors.Wrap(err, "drive")
		}
		if err := os.Rename(local(r.plan.root, m.From), dst); err != nil {
			return errors.Wrap(err, "drive")
		}
		r.manifest.Files[m.File.Path] = r.plan.old.Files[m.From]
		delete(r.manifest.Files, m.From)
		r.prune(m.From)
	}
	if err := r.save(ctx, r.manifest.note); err != nil {
		return err
	}
	if err := r.swapAll(staged); err != nil {
		return err
	}
	maps.Copy(r.manifest.Files, entries)
	if len(r.plan.Delete) == 0 {
		return nil
	}
	return r.save(ctx, r.manifest.note)
}

// ! swapAll takes the old My Tags away first, so a drive that is pulled out never has tags on the wrong tracks. The
// ! staging folder holds them until everything is in place, also if a swap fails.
func (r *runner) swapAll(staged []string) error {
	r.swapping = true
	if r.made[pdb.Path] != nil {
		err := os.Rename(local(r.plan.root, pdb.ExtPath), local(r.plan.root, oldTagsPath))
		if err == nil {
			err = syncDrive(r.plan.root)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.Wrap(err, "drive")
		}
	}
	for _, db := range staged {
		if err := r.swap(db, path.Base(db)); err != nil {
			return err
		}
		if db == pdb.Path && r.made[pdb.ExtPath] != nil {
			if err := syncDrive(r.plan.root); err != nil {
				return errors.Wrap(err, "drive")
			}
		}
	}
	r.swapping = false
	return nil
}

func build(ctx context.Context, db string, t onelib.Tables) ([]byte, error) {
	if db == pdb.Path {
		return pdb.Build(t)
	}
	dir, err := os.MkdirTemp("", "deadsync-*")
	if err != nil {
		return nil, errors.Wrap(err, "drive")
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "library.db")
	if err := onelib.WriteFile(ctx, file, t); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(file)
	return b, errors.Wrap(err, "drive")
}

func (r *runner) remove(file string) error {
	if err := os.Remove(local(r.plan.root, file)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "drive")
	}
	delete(r.manifest.Files, file)
	r.prune(file)
	return nil
}

// ! prune removes the folders that a file leaves empty. Removing one that isn't empty fails, which is fine.
func (r *runner) prune(file string) {
	for dir := path.Dir(file); path.Dir(dir) != "."; dir = path.Dir(dir) {
		if os.Remove(local(r.plan.root, dir)) != nil {
			return
		}
	}
}
