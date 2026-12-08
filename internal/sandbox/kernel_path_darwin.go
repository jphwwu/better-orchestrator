package sandbox

import (
	"bytes"
	"unsafe"

	"golang.org/x/sys/unix"
)

// kernelPath returns the path the kernel reports for an existing file
// through fcntl F_GETPATH: links and firmlinks resolved, names in their
// stored case. Seatbelt
// matches the same form. O_EVTONLY opens without read access, so a
// directory or file the user cannot read still resolves.
func kernelPath(path string) (string, error) {
	fd, err := unix.Open(path, unix.O_EVTONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)

	buffer := make([]byte, unix.PathMax)
	if _, _, errno := unix.Syscall(unix.SYS_FCNTL, uintptr(fd), unix.F_GETPATH, uintptr(unsafe.Pointer(&buffer[0]))); errno != 0 {
		return "", errno
	}
	if end := bytes.IndexByte(buffer, 0); end >= 0 {
		buffer = buffer[:end]
	}
	return string(buffer), nil
}
