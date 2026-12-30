package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Volume is the volume that holds a folder.
type Volume struct {
	ID   uint64
	Free int64 // bytes that this user can write
}

// VolumeOf reads the volume of dir. For a folder that is not there yet, it
// reads the nearest folder above.
func VolumeOf(dir string) (Volume, error) {
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) && dir != filepath.Dir(dir) {
		return VolumeOf(filepath.Dir(dir))
	}
	if err != nil {
		return Volume{}, err
	}
	var v Volume
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		v.ID = uint64(st.Dev) //nolint:unconvert,gosec // the types differ between darwin and linux
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(dir, &disk); err != nil {
		return Volume{}, err
	}
	v.Free = int64(disk.Bavail) * int64(disk.Bsize) //nolint:unconvert,gosec // the types differ between darwin and linux
	return v, nil
}
