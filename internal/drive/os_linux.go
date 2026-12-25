package drive

import (
	"os"

	"golang.org/x/sys/unix"
)

// ! syncDrive waits until everything written to the drive so far is on it.
func syncDrive(root string) error {
	f, err := os.Open(root)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Syncfs(int(f.Fd()))
}

func uncached(f *os.File) { _ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED) }

func dropCompanion(string) {}

func space(root string) (free, block int64, err error) {
	var st unix.Statfs_t
	err = unix.Statfs(root, &st)
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Bsize), err
}
