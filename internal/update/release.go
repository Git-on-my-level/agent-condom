package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func (m Manager) get(ctx context.Context, url string, limit int64, redirectOnly bool) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	if req.URL.Scheme != "https" {
		return nil, 0, errors.New("HTTPS required")
	}
	client := *m.client
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" || len(via) >= 5 {
			return errors.New("invalid release redirect")
		}
		if redirectOnly {
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if redirectOnly && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc, err := resp.Location()
		if err != nil {
			return nil, 0, err
		}
		tag, ok := strings.CutPrefix(loc.String(), m.releases+"/tag/")
		if !ok {
			return nil, 0, errors.New("unexpected release redirect")
		}
		return []byte(tag), resp.StatusCode, nil
	}
	if redirectOnly || resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("release request returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(data)) > limit {
		return nil, 0, errors.New("release response too large")
	}
	return data, resp.StatusCode, err
}

func (m Manager) latest(ctx context.Context) (string, error) {
	var meta struct {
		Tag string `json:"tag_name"`
	}
	data, status, err := m.get(ctx, m.api, 1<<20, false)
	if status == 403 || status == 429 {
		data, _, err = m.get(ctx, m.releases+"/latest", 0, true)
		meta.Tag = string(data)
	} else if err == nil {
		err = json.Unmarshal(data, &meta)
	}
	if err != nil {
		return "", err
	}
	if !release.MatchString(meta.Tag) {
		return "", errors.New("expected a stable release tag")
	}
	return meta.Tag, nil
}

const asset = "acdm-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"

func verify(sums, data []byte) error {
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	found := false
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != asset {
			continue
		}
		if found || !strings.EqualFold(fields[0], digest) {
			return errors.New("ambiguous or mismatched SHA-256 for " + asset)
		}
		found = true
	}
	if !found {
		return errors.New("missing SHA-256 for " + asset)
	}
	return nil
}

func extract(data []byte, out io.Writer) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	limited := &io.LimitedReader{R: gz, N: 160 << 20}
	tr := tar.NewReader(limited)
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || filepath.Base(h.Name) != h.Name || h.Name == ".." {
			return errors.New("unsafe archive entry")
		}
		if h.Name != "acdm" {
			continue
		}
		if found || h.Size <= 0 || h.Size > 128<<20 {
			return errors.New("invalid acdm entry")
		}
		found = true
		if _, err = io.Copy(out, tr); err != nil {
			return err
		}
	}
	if _, err = io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if !found || limited.N == 0 {
		return errors.New("missing binary or oversized archive")
	}
	return nil
}

func probe(ctx context.Context, path, tag string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = append(os.Environ(), "ACDM_UPDATE_CHILD=1")
	cmd.WaitDelay = time.Second
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("version probe: %w", err)
	}
	var result struct{ Version string }
	if json.Unmarshal(data, &result) != nil || result.Version != tag {
		return fmt.Errorf("expected acdm %s", tag)
	}
	return nil
}

func (m Manager) install(ctx context.Context, tag string, s *State, lock *os.File) error {
	original, err := os.Lstat(m.path)
	if err != nil {
		return err
	}
	s.Stage = "download"
	base := m.releases + "/download/" + tag + "/"
	sums, _, err := m.get(ctx, base+"SHA256SUMS", 1<<20, false)
	if err != nil {
		return err
	}
	archive, _, err := m.get(ctx, base+asset, 64<<20, false)
	if err != nil {
		return err
	}
	s.Stage = "verify"
	if err = verify(sums, archive); err != nil {
		return err
	}
	s.Stage = "extract"
	dir := filepath.Dir(m.path)
	f, err := os.CreateTemp(dir, ".acdm-candidate-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = extract(archive, f)
	if err == nil {
		err = f.Chmod(0755)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	s.Stage = "probe"
	if err = probe(ctx, f.Name(), tag); err != nil {
		return err
	}
	s.Stage = "backup"
	current, err := os.Lstat(m.path)
	if err != nil || !os.SameFile(original, current) || !ownsLock(lock) || ctx.Err() != nil {
		return errors.New("install changed or update expired")
	}
	backup := filepath.Join(dir, ".acdm-rollback-"+strings.TrimPrefix(filepath.Base(f.Name()), ".acdm-candidate-"))
	if err = os.Link(m.path, backup); err != nil {
		return err
	}
	s.Stage = "swap"
	if err = os.Rename(f.Name(), m.path); err != nil {
		return errors.Join(err, os.Remove(backup))
	}
	s.Stage = "post_swap_probe"
	if err = probe(ctx, m.path, tag); err != nil {
		if restore := os.Rename(backup, m.path); restore != nil {
			s.Rollback = "failed"
			return fmt.Errorf("restore %s manually: %w", backup, errors.Join(err, restore))
		}
		s.Rollback = "restored"
		return err
	}
	s.Stage = "cleanup"
	return os.Remove(backup)
}
