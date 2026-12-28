package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T) Manager {
	t.Helper()
	for _, key := range []string{"ACDM_AUTO_UPDATE", "ACDM_UPDATE_POLICY", "ACDM_UPDATE_CHILD", "CI"} {
		t.Setenv(key, "")
	}
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	m, err := New("v1.9.0")
	if err != nil {
		t.Fatal(err)
	}
	m.path = filepath.Join(root, "acdm-bin")
	if err = os.WriteFile(m.path, []byte("original"), 0755); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestStatusAndPolicy(t *testing.T) {
	m := fixture(t)
	s, err := m.Status()
	if err != nil || s.Policy != "auto" || s.Source != "default" || !s.Managed || s.SHA != fmt.Sprintf("%x", sha256.Sum256([]byte("original"))) {
		t.Fatal(s, err)
	}
	if _, err = os.Stat(m.dir); !os.IsNotExist(err) {
		t.Fatal("status created config")
	}
	if err = m.SetPolicy("bad"); err == nil {
		t.Fatal("accepted invalid policy")
	}
	if err = m.SetPolicy("notify"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ key, value, source string }{{"", "notify", "config"}, {"ACDM_AUTO_UPDATE", "off", "ACDM_AUTO_UPDATE"}, {"ACDM_UPDATE_POLICY", "auto", "ACDM_UPDATE_POLICY"}} {
		if tc.key != "" {
			t.Setenv(tc.key, tc.value)
		}
		if p, src, err := m.policy(); err != nil || p != tc.value || src != tc.source {
			t.Fatal(p, src, err)
		}
	}
	t.Setenv("ACDM_UPDATE_POLICY", "unknown")
	if _, _, err = m.policy(); err == nil {
		t.Fatal("invalid override enabled auto")
	}
}

func TestGuard(t *testing.T) {
	m := fixture(t)
	for _, v := range []string{"dev", "dev+123", "v1.2.3-dirty", "v1.2.3-4-gabcd", "abc", "v1.02.3"} {
		m.version = v
		if m.unmanaged() == "" {
			t.Fatal(v)
		}
	}
	m.version = "v1.0.0"
	if err := os.Chmod(m.path, 0555); err != nil {
		t.Fatal(err)
	}
	if m.unmanaged() == "" {
		t.Fatal("writable")
	}
	if err := os.Chmod(m.path, 0755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(m.path)
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/Git-on-my-level/agent-condom\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.unmanaged(), "checkout") {
		t.Fatal(m.unmanaged())
	}
	m.path = filepath.Join(root, "hostctl-config", "bin", "acdm")
	if !strings.Contains(m.unmanaged(), "hostctl") {
		t.Fatal(m.unmanaged())
	}
}

func TestLock(t *testing.T) {
	m := fixture(t)
	first, err := m.lock(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.lock(false); err == nil {
		t.Fatal("concurrent lock")
	}
	defer first.Close()
	old := time.Now().Add(-6 * time.Minute)
	if err = os.Chtimes(first.Name(), old, old); err != nil {
		t.Fatal(err)
	}
	next, err := m.lock(false)
	if err != nil {
		t.Fatal(err)
	}
	if ownsLock(first) || !ownsLock(next) {
		t.Fatal("expired lock still owns transaction")
	}
	next.Close()
	again, err := m.lock(false)
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
}

func pack(t *testing.T, script string, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	for _, name := range names {
		h := &tar.Header{Name: name, Mode: 0755, Size: int64(len(script)), Typeflag: tar.TypeReg}
		if name == "link" {
			h.Name = "acdm"
			h.Typeflag = tar.TypeSymlink
			h.Linkname = "../target"
			h.Size = 0
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size != 0 {
			if _, err := io.WriteString(w, script); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtract(t *testing.T) {
	for _, names := range [][]string{{"../acdm"}, {"/acdm"}, {"link"}, {"acdm", "acdm"}, {"acdm", "../escape"}, {"README.md"}} {
		if err := extract(pack(t, "abc", names...), io.Discard); err == nil {
			t.Fatal(names)
		}
	}
	if verify(nil, nil) == nil {
		t.Fatal("missing checksum")
	}
}

func TestTransaction(t *testing.T) {
	for _, tc := range []struct{ name, prelude, stage, rollback string }{
		{"success", "", "", "not_needed"},
		{"mismatch", "", "verify", "not_needed"},
		{"broken", "exit 1", "probe", "not_needed"},
		{"wrong version", `echo '{"version":"v1.0.0"}'; exit 0`, "probe", "not_needed"},
		{"rollback", `case "$0" in */acdm-bin) exit 1;; esac`, "post_swap_probe", "restored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fixture(t)
			script := "#!/bin/sh\n" + tc.prelude + "\n" + `[ "$1" = version ] || exit 1
echo '{"version":"v1.10.0"}'
`
			archive := pack(t, script, "acdm", "README.md", "LICENSE")
			sum := sha256.Sum256(archive)
			if tc.name == "mismatch" {
				sum[0] ^= 1
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api":
					fmt.Fprint(w, `{"tag_name":"v1.10.0"}`)
				case "/download/v1.10.0/SHA256SUMS":
					fmt.Fprintf(w, "%x  %s\n", sum, asset)
				case "/download/v1.10.0/" + asset:
					w.Write(archive)
				default:
					t.Error(r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			m.client, m.api, m.releases = srv.Client(), srv.URL+"/api", srv.URL
			r, err := m.Check(context.Background())
			if err != nil || !r.Available {
				t.Fatal(r, err)
			}
			if _, err = os.Stat(m.dir); !os.IsNotExist(err) {
				t.Fatal("check wrote state")
			}
			r, err = m.Now(context.Background(), false)
			success := tc.stage == ""
			if (err == nil) != success || r.Updated != success {
				t.Fatal(r, err)
			}
			s, err := m.Status()
			if err != nil || s.Stage != tc.stage || s.Rollback != tc.rollback || s.Latest != "v1.10.0" || s.CheckedOn == "" || (s.State.Reason == "") != success {
				t.Fatal(s, err)
			}
			want := "original"
			if success {
				want = script
			}
			if data, err := os.ReadFile(m.path); err != nil || string(data) != want {
				t.Fatal(string(data), err)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(m.path), ".acdm-*")); len(leftovers) > 0 {
				t.Fatal(leftovers)
			}
		})
	}
}

func TestFallbackAndLimits(t *testing.T) {
	m := fixture(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			w.WriteHeader(429)
		case "/latest":
			http.Redirect(w, r, "/tag/v1.8.9", 302)
		case "/down":
			http.Redirect(w, r, "http://example.invalid", 302)
		default:
			fmt.Fprint(w, "too big")
		}
	}))
	defer srv.Close()
	m.client, m.api, m.releases = srv.Client(), srv.URL+"/api", srv.URL
	ctx := context.Background()
	if r, err := m.Check(ctx); err != nil || r.Latest != "v1.8.9" || r.Available {
		t.Fatal(r, err)
	}
	for _, url := range []string{srv.URL, srv.URL + "/down", "http://example.invalid"} {
		if _, _, err := m.get(ctx, url, 3, false); err == nil {
			t.Fatal(url)
		}
	}
}

func TestScheduleSkips(t *testing.T) {
	m := fixture(t)
	for _, name := range []string{"update", "help", "version"} {
		m.Schedule(name, nil, nil)
	}
	m.Schedule("ask", []string{"--help"}, nil)
	t.Setenv("CI", "1")
	m.Schedule("ask", nil, nil)
	t.Setenv("CI", "")
	t.Setenv("ACDM_UPDATE_CHILD", "1")
	m.Schedule("ask", nil, nil)
	t.Setenv("ACDM_UPDATE_CHILD", "")
	for _, p := range []string{"off", "notify"} {
		t.Setenv("ACDM_AUTO_UPDATE", p)
		if msg := m.Schedule("ask", nil, nil); msg != "" {
			t.Fatal(msg)
		}
	}
	if _, err := os.Stat(m.dir); !os.IsNotExist(err) {
		t.Fatal("unexpected worker")
	}
	t.Setenv("ACDM_AUTO_UPDATE", "auto")
	if err := m.save(stateFile, State{CheckedOn: time.Now().UTC().Format(time.DateOnly)}); err != nil {
		t.Fatal(err)
	}
	m.Schedule("ask", nil, nil)
	if _, err := os.Stat(filepath.Join(m.dir, "update.lock")); !os.IsNotExist(err) {
		t.Fatal("checked twice")
	}
}

// Run the real scheduled path in a fresh process, with the same inherited
// descriptor and environment as the detached worker.
func TestScheduledWorker(t *testing.T) {
	if root := os.Getenv("ACDM_TEST_WORKER_ROOT"); root != "" {
		m := Manager{version: "v1.9.0", dir: filepath.Join(root, "acdm"), path: filepath.Join(root, "acdm-bin")}
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api" {
				t.Error("unexpected download", r.URL.Path)
			}
			fmt.Fprint(w, `{"tag_name":"v2.0.0"}`)
		}))
		defer srv.Close()
		m.client, m.api = srv.Client(), srv.URL+"/api"
		if _, err := m.Now(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		return
	}
	m := fixture(t)
	if err := m.SetPolicy("notify"); err != nil {
		t.Fatal(err)
	}
	lock, err := m.lock(false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestScheduledWorker$")
	cmd.Env = append(os.Environ(), "ACDM_UPDATE_CHILD=1", "ACDM_TEST_WORKER_ROOT="+filepath.Dir(m.dir))
	cmd.ExtraFiles = []*os.File{lock}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	s, err := m.Status()
	if err != nil || s.Result != "available" || s.Attempt == "" || s.Latest != "v2.0.0" {
		t.Fatal(s, err)
	}
}

func TestNotifyOnce(t *testing.T) {
	m := fixture(t)
	if err := m.save(stateFile, State{CheckedOn: time.Now().UTC().Format(time.DateOnly), Latest: "v2.0.0"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACDM_UPDATE_POLICY", "notify")
	if notice := m.Schedule("status", nil, nil); notice != "" {
		t.Fatal("notice without terminal")
	}
	if notice := m.schedule("notify"); !strings.Contains(notice, "v2.0.0") {
		t.Fatal(notice)
	}
	if notice := m.schedule("notify"); notice != "" {
		t.Fatal("duplicate notice")
	}
}
