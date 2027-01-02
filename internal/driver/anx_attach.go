package driver

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const maxDeskAttachment = 4 << 20

type deskAttachment struct {
	ID      string `json:"id"`
	Caption string `json:"caption,omitempty"`
	Role    string `json:"role,omitempty"`
}

// attach uploads local images and returns the references the ask carries. All
// files are checked before the first upload. Any failure fails the delivery, so
// a human never decides without an image the asker relied on.
func (d *Desk) attach(ctx context.Context, deliveryID string, list []types.Attachment) ([]deskAttachment, error) {
	type image struct {
		data        []byte
		contentType string
	}
	refs := make([]deskAttachment, len(list))
	images := make([]image, len(list))
	for i, a := range list {
		refs[i] = deskAttachment{ID: strings.TrimSpace(a.ID), Caption: a.Caption, Role: a.Role}
		if refs[i].ID != "" {
			continue
		}
		data, contentType, err := readImage(a.Path)
		if err != nil {
			return nil, fmt.Errorf("%w: attachment %q: %w", types.ErrRejected, a.Path, err)
		}
		images[i] = image{data, contentType}
	}
	for i, img := range images {
		if img.data == nil {
			continue
		}
		// The ask embeds the returned ID, so a retry needs the same one back to
		// keep the ask's own idempotency key valid.
		key := fmt.Sprintf("%x", sha256.Sum256(append([]byte(deliveryID+"\n"), img.data...)))
		var stored struct {
			ID string `json:"id"`
		}
		err := d.send(ctx, "/attachments", key, img.contentType, img.data, &stored)
		if err == nil && strings.TrimSpace(stored.ID) == "" {
			err = errors.New("Desk returned no attachment id")
		}
		if err != nil {
			// No ask exists yet, so a failed upload is safe to repeat.
			class := types.ErrTransient
			if errors.Is(err, types.ErrRejected) || errors.Is(err, types.ErrPermanent) || errors.Is(err, ErrDeskConflict) {
				class = types.ErrRejected
			}
			return nil, fmt.Errorf("%w: upload attachment %q: %v", class, list[i].Path, err)
		}
		refs[i].ID = stored.ID
	}
	return refs, nil
}

// readImage reads a PNG, JPEG or WebP, going by its content and not its name.
func readImage(path string) ([]byte, string, error) {
	// Check before opening so a FIFO cannot block.
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxDeskAttachment+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxDeskAttachment {
		return nil, "", errors.New("larger than 4 MiB")
	}
	contentType := http.DetectContentType(data)
	switch contentType {
	case "image/png", "image/jpeg", "image/webp":
		return data, contentType, nil
	}
	return nil, "", errors.New("not a PNG, JPEG or WebP image")
}
