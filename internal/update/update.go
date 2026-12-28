// Package update manages self-updates for writable release installations.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type Manager struct {
	version, path, dir string
	client             *http.Client
	api, releases      string
}

func New(version string) (Manager, error) {
	p, err := os.Executable()
	if err != nil {
		return Manager{}, err
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return Manager{}, err
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return Manager{}, err
		}
		dir = filepath.Join(home, ".config")
	}
	return Manager{version: version, path: p, dir: filepath.Join(dir, "acdm"), client: http.DefaultClient,
		api:      "https://api.github.com/repos/Git-on-my-level/agent-condom/releases/latest",
		releases: "https://github.com/Git-on-my-level/agent-condom/releases"}, nil
}

var release = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func newer(tag, current string) bool {
	a, b := release.FindStringSubmatch(tag), release.FindStringSubmatch(current)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		if len(a[i]) != len(b[i]) {
			return len(a[i]) > len(b[i])
		}
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

func (m Manager) unmanaged() string {
	if !release.MatchString(m.version) {
		return "not a stable release build"
	}
	for dir := filepath.Dir(m.path); ; dir = filepath.Dir(dir) {
		switch filepath.Base(dir) {
		case "hostctl-config", "config-source", "config-sources":
			return "hostctl config source"
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			mod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
			if strings.Contains(string(mod), "Git-on-my-level/agent-condom") {
				return "agent-condom checkout"
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, p := range []string{m.path, filepath.Dir(m.path)} {
		info, err := os.Lstat(p)
		if err != nil || info.Mode().Perm()&0222 == 0 || syscall.Access(p, 2) != nil {
			return "install path is not writable"
		}
		if p == m.path && !info.Mode().IsRegular() {
			return "not a regular binary"
		}
		if p != m.path && syscall.Access(p, 1) != nil {
			return "install directory is not searchable"
		}
	}
	return ""
}

type State struct {
	CheckedOn string `json:"checked_on"`
	Latest    string `json:"latest_version"`
	Attempt   string `json:"last_automatic_attempt_at"`
	Result    string `json:"last_automatic_result"`
	Stage     string `json:"failure_stage"`
	Reason    string `json:"failure_reason"`
	Rollback  string `json:"rollback"`
	Notified  string `json:"notified_on,omitempty"`
}

type Status struct {
	State
	Version string `json:"current_version"`
	Path    string `json:"install_path"`
	SHA     string `json:"binary_sha256"`
	Managed bool   `json:"managed"`
	Reason  string `json:"unmanaged_reason"`
	Policy  string `json:"policy"`
	Source  string `json:"policy_source"`
}

const stateFile = "update-state.json"
const policyFile = "update-policy.json"

func (m Manager) read(name string, v any) error {
	data, err := os.ReadFile(filepath.Join(m.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func (m Manager) save(name string, v any) error {
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(m.dir, ".update-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(v)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(m.dir, name))
}

func ValidPolicy(p string) bool { return p == "auto" || p == "notify" || p == "off" }

func (m Manager) SetPolicy(p string) error {
	if !ValidPolicy(p) {
		return errors.New("use auto, notify or off")
	}
	return m.save(policyFile, map[string]string{"policy": p})
}

func (m Manager) policy() (string, string, error) {
	for _, key := range []string{"ACDM_UPDATE_POLICY", "ACDM_AUTO_UPDATE"} {
		if p := os.Getenv(key); p != "" {
			if !ValidPolicy(p) {
				return "", key, fmt.Errorf("invalid %s", key)
			}
			return p, key, nil
		}
	}
	var cfg struct{ Policy string }
	data, err := os.ReadFile(filepath.Join(m.dir, policyFile))
	if errors.Is(err, os.ErrNotExist) {
		return "auto", "default", nil
	}
	if err != nil {
		return "", "config", err
	}
	if err = json.Unmarshal(data, &cfg); err != nil {
		return "", "config", err
	}
	if !ValidPolicy(cfg.Policy) {
		return "", "config", errors.New("invalid update policy")
	}
	return cfg.Policy, "config", nil
}

func (m Manager) Status() (Status, error) {
	s := Status{Version: m.version, Path: m.path, Reason: m.unmanaged()}
	s.Managed = s.Reason == ""
	var err error
	s.Policy, s.Source, err = m.policy()
	if err != nil {
		return s, err
	}
	if err = m.read(stateFile, &s.State); err != nil {
		return s, err
	}
	f, err := os.Open(m.path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return s, err
	}
	s.SHA = fmt.Sprintf("%x", h.Sum(nil))
	return s, nil
}

type Result struct {
	Current   string `json:"current_version"`
	Latest    string `json:"latest_version"`
	Available bool   `json:"update_available"`
	Updated   bool   `json:"updated"`
}

func (m Manager) Check(ctx context.Context) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tag, err := m.latest(ctx)
	return Result{Current: m.version, Latest: tag, Available: newer(tag, m.version)}, err
}

func (m Manager) Now(ctx context.Context, scheduled bool) (Result, error) {
	if reason := m.unmanaged(); reason != "" {
		return Result{}, fmt.Errorf("unmanaged install: %s", reason)
	}
	lock, err := m.lock(scheduled)
	if err != nil {
		return Result{}, err
	}
	defer lock.Close()
	var s State
	if err = m.read(stateFile, &s); err != nil {
		return Result{}, err
	}
	now := time.Now().UTC()
	policy := "auto"
	if scheduled {
		policy, _, err = m.policy()
		if err != nil || policy == "off" || s.CheckedOn == now.Format(time.DateOnly) {
			return Result{}, err
		}
		s.Attempt = now.Format(time.RFC3339)
		s.Result = "started"
	}
	s.CheckedOn = now.Format(time.DateOnly)
	s.Stage, s.Reason, s.Rollback = "", "", "not_needed"
	if err = m.save(stateFile, s); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	s.Stage = "check"
	r, err := m.Check(ctx)
	if err == nil {
		s.Latest = r.Latest
		if r.Available && policy == "auto" {
			err = m.install(ctx, r.Latest, &s, lock)
			r.Updated = err == nil
		}
	}
	if err != nil {
		s.Reason = err.Error()
		if scheduled {
			s.Result = "failed"
		}
	} else {
		s.Stage = ""
		if scheduled {
			switch {
			case r.Updated:
				s.Result = "updated"
			case r.Available:
				s.Result = "available"
			default:
				s.Result = "current"
			}
		}
	}
	if !ownsLock(lock) {
		return r, errors.New("update lock expired")
	}
	return r, errors.Join(err, m.save(stateFile, s))
}
