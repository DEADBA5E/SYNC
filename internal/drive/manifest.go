package drive

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"github.com/DEADBA5E/CDB/onelib"
	"github.com/cockroachdb/errors"

	"github.com/DEADBA5E/SYNC/internal/library"
	"github.com/DEADBA5E/SYNC/pdb"
)

const (
	manifestPath    = "PIONEER/deadsync.json"
	manifestVersion = 1
)

// ! databases are what rekordbox keeps on a drive. exportExt.pdb holds My Tags for export.pdb.
var databases = []string{pdb.Path, pdb.ExtPath, onelib.LibraryPath}

// ! An entry without a key is a file that was about to be written, and an empty one may also be damaged.
// ! A foreign one is still the file of another program that was there before.
type entry struct {
	Foreign bool   `json:"foreign,omitempty"`
	Key     string `json:"key,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Size    int64  `json:"size,omitempty"`
}

// ! damaged is for databases, whose entries are only empty once a check found them unusable: until a new one is swapped
// ! in, the old one is still there with all that players added to it.
func (e entry) damaged() bool { return e == entry{} }

type manifest struct {
	Files   map[string]entry `json:"files"`
	Version int              `json:"version"`
}

func local(root, p string) string { return filepath.Join(root, filepath.FromSlash(p)) }

func readManifest(root string) (m manifest, found bool, err error) {
	m = manifest{Files: map[string]entry{}, Version: manifestVersion}
	b, err := os.ReadFile(local(root, manifestPath))
	if errors.Is(err, fs.ErrNotExist) {
		return m, false, nil
	}
	if err != nil {
		return m, false, errors.Wrap(err, "drive")
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, true, errors.Wrapf(err, "drive: %s is damaged", manifestPath)
	}
	if m.Version != manifestVersion {
		return m, true, errors.Newf("drive: written by another version of deadsync (%d, not %d)", m.Version, manifestVersion)
	}
	for p := range m.Files {
		if !fs.ValidPath(p) || p == "." || !filepath.IsLocal(filepath.FromSlash(p)) {
			return m, true, errors.Newf("drive: %s lists %q, which isn't on the drive", manifestPath, p)
		}
	}
	return m, true, nil
}

func (m manifest) write(root string) error {
	b, err := json.Marshal(m)
	if err != nil {
		return errors.Wrap(err, "drive")
	}
	tmp := local(root, stagingPath+"/manifest")
	if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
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
	return errors.Wrap(os.Rename(tmp, local(root, manifestPath)), "drive")
}

func (m manifest) folded() map[string]string {
	out := map[string]string{}
	for p := range maps.Keys(m.Files) {
		out[library.Fold(p)] = p
	}
	return out
}
