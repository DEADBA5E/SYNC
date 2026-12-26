package drive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"golang.org/x/sync/errgroup"

	"github.com/DEADBA5E/SYNC/internal/library"
	"github.com/DEADBA5E/SYNC/pdb"
)

const readers = 2

type Report struct {
	Bad   []string
	Bytes int64
	Files int
}

// ! Verify reads every file back from the drive itself, not from memory, and compares it with what was copied.
// ! Players write to the databases, so a changed one is fine if it can be read and its files are there.
// ! Files that are wrong are written again by the next export.
func Verify(ctx context.Context, root string, progress Progress) (Report, error) {
	m, found, err := readManifest(ctx, root)
	if err != nil {
		return Report{}, err
	}
	if !found {
		return Report{}, errors.Newf("%s has no library written by deadsync", root)
	}
	if err := syncDrive(root); err != nil {
		return Report{}, errors.Wrap(err, "drive")
	}
	files := slices.Sorted(maps.Keys(m.Files))
	report := Report{Files: len(files)}
	var total int64
	for _, f := range files {
		total += m.Files[f].Size
	}
	problems := make([]string, len(files))
	reads := make([]int64, len(files))
	done := make(chan int, len(files))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(readers + 1)
	g.Go(func() error {
		var sum int64
		for range files {
			select {
			case i := <-done:
				sum += reads[i]
				if progress != nil {
					progress(sum, total, files[i])
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	for i, f := range files {
		g.Go(func() (err error) {
			problems[i], reads[i], err = check(ctx, root, f, m)
			done <- i
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return Report{}, err
	}
	broken := false
	for i, p := range problems {
		report.Bytes += reads[i]
		if p != "" {
			report.Bad = append(report.Bad, files[i]+": "+p)
			if m.Files[files[i]].Key != "" {
				m.Files[files[i]], broken = entry{}, true
			}
		}
	}
	if !broken {
		return report, nil
	}
	stopped := unfinished(root)
	err = m.write(ctx, root)
	if !stopped {
		err = errors.CombineErrors(err, os.RemoveAll(local(root, stagingPath)))
	}
	return report, errors.Wrap(err, "the drive can't be marked for repair")
}

func check(ctx context.Context, root, file string, m manifest) (problem string, n int64, err error) {
	want := m.Files[file]
	if want.Key == "" {
		return "was never finished", 0, nil
	}
	sum, n, err := hashFile(ctx, local(root, file))
	if ctx.Err() != nil {
		return "", n, ctx.Err()
	}
	if err != nil {
		return readable(err), n, nil
	}
	if sum == want.SHA256 {
		return "", n, nil
	}
	if !slices.Contains(databases, file) {
		return "differs from what was copied", n, nil
	}
	if file == pdb.ExtPath {
		b, err := os.ReadFile(local(root, file))
		if err == nil {
			_, err = pdb.Retag(b, nil)
		}
		if err != nil {
			return "can't be read: " + err.Error(), n, nil
		}
		return "", n, nil
	}
	refs, err := references(ctx, local(root, file), file)
	if err != nil {
		return "can't be read: " + err.Error(), n, nil
	}
	known := m.folded()
	for _, r := range refs {
		if _, ok := known[library.Fold(strings.TrimPrefix(r, "/"))]; !ok {
			return "needs " + r + ", which isn't there", n, nil
		}
	}
	return "", n, nil
}

func readable(err error) string {
	if errors.Is(err, os.ErrNotExist) {
		return "is missing"
	}
	return "can't be read: " + err.Error()
}

func hashFile(ctx context.Context, file string) (string, int64, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	uncached(f)
	h := sha256.New()
	buf := make([]byte, blockSize)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", total, err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		total += int64(n)
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), total, nil
		}
		if err != nil {
			return "", total, err
		}
	}
}

func references(ctx context.Context, file, name string) ([]string, error) {
	t, err := tables(ctx, file, name)
	if err != nil {
		return nil, err
	}
	var out []string
	for table, cols := range map[string][]string{"content": {"analysisDataFilePath", "path"}, "image": {"path"}} {
		for _, r := range t.Tables[table].Rows {
			for _, c := range cols {
				if s, ok := r[c].(string); ok && s != "" {
					out = append(out, s)
				}
			}
		}
	}
	return out, nil
}
