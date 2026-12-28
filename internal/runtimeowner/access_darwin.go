package runtimeowner

import (
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Inspect only the target. MNT_NOWAIT reads cached kernel metadata without
// touching the mounts mentioned in a warning.
func unrelatedMountWarnings(path string) mountWarnings {
	var dir unix.Stat_t
	var fs unix.Statfs_t
	if unix.Lstat(path, &dir) != nil || dir.Mode&unix.S_IFMT != unix.S_IFDIR || unix.Statfs(path, &fs) != nil ||
		fs.Flags&unix.MNT_LOCAL == 0 || fs.Fsid.Val[0] != dir.Dev || dir.Dev == 0 {
		return nil
	}
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil || n < 1 {
		return nil
	}
	mounts := make([]unix.Statfs_t, n+1)
	count, err := unix.Getfsstat(mounts, unix.MNT_NOWAIT)
	if err != nil || count != n {
		return nil
	}
	return smbWarnings(path, fs.Fsid, mounts[:count])
}

// Generate the one known three-line message from the mount table. The
// device in macOS lsof's "assuming" line is hexadecimal without a prefix.
// Extra output, unknown formats and ambiguous mount points stay blocking.
func smbWarnings(path string, local unix.Fsid, mounts []unix.Statfs_t) mountWarnings {
	warnings := make(mountWarnings)
	for i := range mounts {
		m := &mounts[i]
		point := unix.ByteSliceToString(m.Mntonname[:])
		if point == path || strings.HasPrefix(point, path+"/") {
			return nil
		}
		dev := m.Fsid.Val[0]
		if unix.ByteSliceToString(m.Fstypename[:]) != "smbfs" || m.Flags&unix.MNT_LOCAL != 0 ||
			dev == 0 || dev == local.Val[0] || !filepath.IsAbs(point) || point == "/" || filepath.Clean(point) != point ||
			strings.ContainsAny(point, "\r\n") || strings.HasPrefix(path, point+"/") {
			continue
		}
		for j := range mounts {
			if i != j && (mounts[j].Fsid.Val[0] == dev || unix.ByteSliceToString(mounts[j].Mntonname[:]) == point) {
				return nil
			}
		}
		message := fmt.Sprintf("lsof: WARNING: can't stat() smbfs file system %s\n      Output information may be incomplete.\n      assuming \"dev=%x\" from mount table\n", point, uint32(dev))
		warnings[message] = mountPair{local.Val, m.Fsid.Val}
	}
	return warnings
}
