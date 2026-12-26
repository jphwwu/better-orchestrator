package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"golang.org/x/sys/unix"
)

type socketOwner struct {
	Boot     string
	Process  runtimeowner.Process
	Device   uint64
	Inode    uint64
	Modified time.Time
}

type registeredSocket struct {
	listener *net.UnixListener
	path     string
	file     string
	owner    socketOwner
}

// registerSocket runs under the service lock. A prior socket is replaced only
// if the previous service registered this exact socket and has since exited.
func registerSocket(dir string, actor role) (registeredSocket, error) {
	socket := registeredSocket{path: socketPath(dir, actor), file: filepath.Join(dir, "."+string(actor)+".socket-owner")}
	if _, err := os.Lstat(socket.path); err == nil {
		previous, err := readSocketOwner(socket.file)
		if err == nil {
			err = removeRegisteredSocket(socket.path, previous, true)
		}
		if err != nil {
			return socket, fmt.Errorf("keep socket %s: %w; inspect the socket and its owner with lsof before clearing it", socket.path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return socket, err
	} else if previous, err := readSocketOwner(socket.file); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = checkFormerSocketOwner(previous)
		}
		if err != nil {
			return socket, fmt.Errorf("keep socket registration %s: %w; inspect the recorded service before clearing it", socket.file, err)
		}
	}
	process, err := runtimeowner.CurrentProcess()
	boot := runtimeowner.CurrentBoot()
	if err != nil || process.Started <= 0 || boot == "" {
		return socket, fmt.Errorf("cannot establish the service's process identity: %v", err)
	}
	listener, err := listen(dir, actor)
	if err != nil {
		return socket, err
	}
	// Go's listener otherwise unlinks by pathname when it closes.
	listener.SetUnlinkOnClose(false)
	socket.listener = listener
	info, err := os.Lstat(socket.path)
	if err == nil {
		err = checkPrivateInfo(socket.path, info, os.ModeSocket, 0600)
	}
	if err != nil {
		_ = listener.Close()
		return socket, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	socket.owner = socketOwner{
		Boot: boot, Process: process, Device: uint64(stat.Dev), Inode: uint64(stat.Ino), Modified: info.ModTime(),
	}
	if err := saveSocketOwner(socket.file, socket.owner); err != nil {
		socket.close()
		return socket, err
	}
	return socket, nil
}

func (socket registeredSocket) close() {
	_ = socket.listener.Close()
	if err := removeRegisteredSocket(socket.path, socket.owner, false); err != nil {
		log.Printf("keep socket %s: %v; inspect the socket and its owner with lsof", socket.path, err)
		return
	}
	if current, err := readSocketOwner(socket.file); err == nil && current.Boot == socket.owner.Boot &&
		current.Process == socket.owner.Process && current.Device == socket.owner.Device &&
		current.Inode == socket.owner.Inode && current.Modified.Equal(socket.owner.Modified) {
		if err := os.Remove(socket.file); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("remove socket registration %s: %v", socket.file, err)
		}
	}
}

func removeRegisteredSocket(path string, owner socketOwner, previous bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := checkPrivateInfo(path, info, os.ModeSocket, 0600); err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if owner.Device != uint64(stat.Dev) || owner.Inode != uint64(stat.Ino) || !owner.Modified.Equal(info.ModTime()) {
		return errors.New("the socket does not match the registration")
	}
	if previous {
		if err := checkFormerSocketOwner(owner); err != nil {
			return err
		}
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		_ = conn.Close()
		return errors.New("a process accepts connections on this socket")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("could not establish that the socket is idle: %w", err)
	}
	if current, err := os.Lstat(path); err != nil || !os.SameFile(info, current) || !owner.Modified.Equal(current.ModTime()) {
		return errors.New("the socket changed while it was checked")
	}
	return os.Remove(path)
}

func checkFormerSocketOwner(owner socketOwner) error {
	boot := runtimeowner.CurrentBoot()
	if owner.Boot == "" || boot == "" || owner.Process.PID <= 1 || owner.Process.Started <= 0 {
		return errors.New("the registered service's identity is unknown")
	}
	if owner.Boot == boot {
		ended, err := runtimeowner.ProcessEnded(owner.Process)
		if err != nil {
			return fmt.Errorf("could not check the registered service: %w", err)
		}
		if !ended {
			return errors.New("the registered service still runs")
		}
	}
	return nil
}

func readSocketOwner(path string) (socketOwner, error) {
	var owner socketOwner
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return owner, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return owner, err
	}
	if err := checkPrivateInfo(path, info, 0, 0600); err != nil {
		return owner, err
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return owner, err
	}
	if len(data) > 4096 {
		return owner, errors.New("the socket registration is too large")
	}
	err = json.Unmarshal(data, &owner)
	return owner, err
}

func saveSocketOwner(path string, owner socketOwner) error {
	data, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".socket-owner-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
