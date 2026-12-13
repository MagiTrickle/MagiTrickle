package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// pidFile is the PID file of this process. The lock on it, not its content, keeps a second instance from starting:
// the kernel drops the lock however the process ends, so a file left by a crash or a power cut blocks nothing.
type pidFile struct {
	file *os.File
}

type alreadyRunningError struct {
	pid string // empty if the other instance has not written it yet
}

func (e *alreadyRunningError) Error() string {
	if e.pid == "" {
		return "another process is already running"
	}
	return fmt.Sprintf("process %s is already running", e.pid)
}

// acquirePIDFile locks the PID file and writes the current PID there.
func acquirePIDFile(path string) (*pidFile, error) {
	for {
		file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			return nil, err
		}
		locked, err := lockPIDFile(file, path)
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		if !locked {
			_ = file.Close()
			continue
		}
		if err := writePID(file); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("failed to write PID: %w", err)
		}
		return &pidFile{file: file}, nil
	}
}

// lockPIDFile reports false if the previous owner removed the file between its opening and locking: the lock is then
// on a file nobody else can see.
func lockPIDFile(file *os.File, path string) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		data, _ := io.ReadAll(file)
		return false, &alreadyRunningError{pid: string(bytes.TrimSpace(data))}
	}
	if err != nil {
		return false, fmt.Errorf("failed to lock: %w", err)
	}

	opened, err := file.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(opened, current), nil
}

func writePID(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err := file.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	return err
}

// release removes the file before unlocking it, so the file of the next instance is never the one removed.
func (p *pidFile) release() {
	_ = os.Remove(p.file.Name())
	_ = p.file.Close()
}
