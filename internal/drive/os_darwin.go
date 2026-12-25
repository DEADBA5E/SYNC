package drive

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ! syncDrive waits until everything written to the drive so far is on it. macOS has no public call that does
// ! this for one volume and waits, except the file system control that its own sync_volume_np uses.
func syncDrive(root string) error {
	const (
		ffsctl     = 245
		full       = 1
		syncVolume = 0x80044101
		wait       = 2
	)
	f, err := os.Open(root)
	if err != nil {
		return err
	}
	defer f.Close()
	flags := uint32(full | wait)
	if _, _, errno := syscall.Syscall6(ffsctl, f.Fd(), syncVolume, uintptr(unsafe.Pointer(&flags)), 0, 0, 0); errno != 0 {
		return unix.Sync()
	}
	return nil
}

func uncached(f *os.File) { _, _ = unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1) }

// ! dropCompanion removes the ._ file that macOS puts beside a file or folder it has just made on a FAT drive. It holds
// ! which app made the file, which macOS doesn't let anyone turn off, and it stays away once it is removed.
func dropCompanion(file string) {
	_ = os.Remove(filepath.Join(filepath.Dir(file), "._"+filepath.Base(file)))
}

func space(root string) (free, block int64, err error) {
	var st unix.Statfs_t
	err = unix.Statfs(root, &st)
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Bsize), err
}
