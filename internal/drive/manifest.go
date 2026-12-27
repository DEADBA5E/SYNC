package drive

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/DEADBA5E/CDB/onelib"
	"github.com/cockroachdb/errors"
	_ "modernc.org/sqlite"

	"github.com/DEADBA5E/SYNC/internal/library"
	"github.com/DEADBA5E/SYNC/pdb"
)

const (
	journalPath     = stagingPath + "/deadsync.db"
	manifestPath    = "PIONEER/deadsync.db"
	manifestSchema  = `CREATE TABLE files (path TEXT PRIMARY KEY, foreign_file INTEGER NOT NULL, key TEXT NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL) STRICT, WITHOUT ROWID`
	manifestVersion = 1
)

// ! databases are what rekordbox keeps on a drive. exportExt.pdb holds My Tags for export.pdb.
var databases = []string{pdb.Path, pdb.ExtPath, onelib.LibraryPath}

// ! gone is the journal's entry for a file that the receipt has and the drive doesn't.
var gone = entry{Size: -1}

// ! An entry without a key is a file that was about to be written, and an empty one may also be damaged.
// ! A foreign one is still the file of another program that was there before.
type entry struct {
	Foreign bool
	Key     string
	SHA256  string
	Size    int64
}

// ! damaged is for databases, whose entries are only empty once a check found them unusable: until a new one is swapped
// ! in, the old one is still there with all that players added to it.
func (e entry) damaged() bool { return e == entry{} }

// ! The receipt lists every file, so with a big library it is slow to write. An export only writes it at the end, and
// ! notes what is different until then in a journal in the staging folder. Without a receipt that can be read, receipt is
// ! nil.
type manifest struct {
	Files   map[string]entry
	Version int
	receipt map[string]entry
}

func local(root, p string) string { return filepath.Join(root, filepath.FromSlash(p)) }

func readManifest(ctx context.Context, root string) (m manifest, found bool, err error) {
	m, found, err = readList(ctx, root, manifestPath)
	if !found || err != nil {
		return m, found, err
	}
	m.receipt = maps.Clone(m.Files)
	journal, _, err := readList(ctx, root, journalPath)
	if err != nil {
		return m, true, err
	}
	for p, e := range journal.Files {
		if e == gone {
			delete(m.Files, p)
		} else {
			m.Files[p] = e
		}
	}
	return m, true, nil
}

func readList(ctx context.Context, root, file string) (m manifest, found bool, err error) {
	m = manifest{Files: map[string]entry{}, Version: manifestVersion}
	b, err := os.ReadFile(local(root, file))
	if errors.Is(err, fs.ErrNotExist) {
		return m, false, nil
	}
	if err != nil {
		return m, false, errors.Wrap(err, "drive")
	}
	if err := m.decode(ctx, b); err != nil {
		if ctx.Err() != nil {
			return m, true, ctx.Err()
		}
		return m, true, errors.Wrapf(err, "drive: %s is damaged", file)
	}
	if m.Version != manifestVersion {
		return m, true, errors.Newf("drive: written by another version of deadsync (%d, not %d)", m.Version, manifestVersion)
	}
	for p := range m.Files {
		if !fs.ValidPath(p) || p == "." || !filepath.IsLocal(filepath.FromSlash(p)) {
			return m, true, errors.Newf("drive: %s lists %q, which isn't on the drive", file, p)
		}
	}
	return m, true, nil
}

// ! inMemory opens a database that is never a file, so that SQLite doesn't lock or journal on the drive.
func inMemory(ctx context.Context, use func(*sql.Conn) error) (err error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer func() { err = errors.CombineErrors(err, db.Close()) }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.CombineErrors(err, conn.Close()) }()
	return use(conn)
}

func (m *manifest) decode(ctx context.Context, b []byte) error {
	return inMemory(ctx, func(conn *sql.Conn) error {
		if err := conn.Raw(func(c any) error { return c.(interface{ Deserialize([]byte) error }).Deserialize(b) }); err != nil {
			return err
		}
		if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&m.Version); err != nil || m.Version != manifestVersion {
			return err
		}
		rows, err := conn.QueryContext(ctx, `SELECT path, foreign_file, key, sha256, size FROM files`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e entry
			var p string
			if err := rows.Scan(&p, &e.Foreign, &e.Key, &e.SHA256, &e.Size); err != nil {
				return err
			}
			m.Files[p] = e
		}
		return rows.Err()
	})
}

func (m manifest) encode(ctx context.Context) (b []byte, err error) {
	err = inMemory(ctx, func(conn *sql.Conn) error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, manifestSchema+fmt.Sprintf(`; PRAGMA user_version = %d`, m.Version)); err != nil {
			return err
		}
		add, err := tx.PrepareContext(ctx, `INSERT INTO files (path, foreign_file, key, sha256, size) VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer add.Close()
		for _, p := range slices.Sorted(maps.Keys(m.Files)) {
			e := m.Files[p]
			if _, err := add.ExecContext(ctx, p, e.Foreign, e.Key, e.SHA256, e.Size); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return conn.Raw(func(c any) (err error) {
			b, err = c.(interface{ Serialize() ([]byte, error) }).Serialize()
			return err
		})
	})
	return b, errors.Wrap(err, "drive")
}

// ! write replaces the receipt, and then drops the journal, which is about the old one.
func (m *manifest) write(ctx context.Context, root string) error {
	if err := m.put(ctx, root, manifestPath); err != nil {
		return err
	}
	m.receipt = maps.Clone(m.Files)
	journal := local(root, journalPath)
	if _, err := os.Stat(journal); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := syncDrive(root); err != nil {
		return errors.Wrap(err, "drive")
	}
	return errors.Wrap(os.Remove(journal), "drive")
}

// ! note writes only what is different from the receipt.
func (m *manifest) note(ctx context.Context, root string) error {
	if m.receipt == nil {
		return m.write(ctx, root)
	}
	journal := manifest{Files: map[string]entry{}, Version: m.Version}
	for p, e := range m.Files {
		if was, ok := m.receipt[p]; !ok || was != e {
			journal.Files[p] = e
		}
	}
	for p := range m.receipt {
		if _, ok := m.Files[p]; !ok {
			journal.Files[p] = gone
		}
	}
	return journal.put(ctx, root, journalPath)
}

// ! put also works for an export that was stopped, whose list matters most.
func (m manifest) put(ctx context.Context, root, file string) error {
	b, err := m.encode(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	tmp := local(root, stagingPath+"/manifest")
	if err := makeDir(filepath.Dir(tmp)); err != nil {
		return errors.Wrap(err, "drive")
	}
	f, err := os.Create(tmp)
	if err != nil {
		return errors.Wrap(err, "drive")
	}
	_, err = f.Write(b)
	if err := errors.CombineErrors(errors.CombineErrors(err, f.Sync()), f.Close()); err != nil {
		return errors.Wrap(err, "drive")
	}
	dropCompanion(tmp)
	return errors.Wrap(os.Rename(tmp, local(root, file)), "drive")
}

func (m manifest) folded() map[string]string {
	out := map[string]string{}
	for p := range maps.Keys(m.Files) {
		out[library.Fold(p)] = p
	}
	return out
}
