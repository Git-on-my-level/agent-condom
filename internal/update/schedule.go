package update

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"
	"unsafe"
)

// The kernel releases a dead worker’s lock even on SIGKILL.
// Pass the open description to the worker so concurrent invocations can't
// spawn duplicate workers between Start and the first state write.
func (m Manager) lock(inherited bool) (*os.File, error) {
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(m.dir, "update.lock")
	var f *os.File
	if inherited {
		if os.Getenv("ACDM_UPDATE_CHILD") != "1" {
			return nil, errors.New("scheduled updates require a worker")
		}
		f = os.NewFile(3, path)
		if !ownsLock(f) || syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return nil, errors.New("missing update lock")
		}
		syscall.CloseOnExec(3)
		return f, nil
	}
	// Serialize reclamation so two contenders cannot unlink each other's lock.
	guard, err := os.Open(m.dir)
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	if err = syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, err
	}
	for {
		f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return nil, err
		}
		info, statErr := f.Stat()
		if statErr != nil || !info.Mode().IsRegular() {
			f.Close()
			return nil, errors.New("invalid update lock")
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			if _, err = f.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0); err != nil {
				f.Close()
				return nil, err
			}
			return f, nil
		}
		f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Since(info.ModTime()) <= 5*time.Minute {
			return nil, errors.New("update already in progress")
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	}
}

func ownsLock(f *os.File) bool {
	held, err := f.Stat()
	current, statErr := os.Stat(f.Name())
	return err == nil && statErr == nil && os.SameFile(held, current)
}

func terminal(f *os.File) bool {
	if f == nil {
		return false
	}
	var size [4]uint16
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	return errno == 0
}

// Schedule does no network work and never waits for an update or a lock.
func (m Manager) Schedule(name string, args []string, stderr *os.File) string {
	if name == "update" || name == "help" || name == "version" ||
		slices.Contains(args, "--help") || slices.Contains(args, "-h") || slices.Contains(args, "help") ||
		os.Getenv("CI") != "" || os.Getenv("ACDM_UPDATE_CHILD") == "1" || !release.MatchString(m.version) {
		return ""
	}
	policy, _, err := m.policy()
	if err != nil || policy == "off" || policy == "notify" && !terminal(stderr) || m.unmanaged() != "" {
		return ""
	}
	return m.schedule(policy)
}

func (m Manager) schedule(policy string) string {
	today := time.Now().UTC().Format(time.DateOnly)
	var s State
	if m.read(stateFile, &s) != nil {
		return ""
	}
	if s.CheckedOn == today && (policy != "notify" || s.Notified == today || !newer(s.Latest, m.version)) {
		return ""
	}
	lock, err := m.lock(false)
	if err != nil {
		return ""
	}
	defer lock.Close()
	if m.read(stateFile, &s) != nil {
		return ""
	}
	if s.CheckedOn == today {
		if policy == "notify" && s.Notified != today && newer(s.Latest, m.version) {
			s.Notified = today
			if m.save(stateFile, s) == nil {
				return "acdm " + s.Latest + " available. Run acdm update now"
			}
		}
		return ""
	}
	cmd := exec.Command(m.path, "update", "now", "--scheduled")
	cmd.Env = append(os.Environ(), "ACDM_UPDATE_CHILD=1")
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
	return ""
}
