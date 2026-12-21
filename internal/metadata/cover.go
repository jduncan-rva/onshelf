package metadata

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const maxCoverBytes = 5 << 20 // 5 MB

var coverExtensions = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
}

// DownloadCover validates MIME type and size, saves to coversDir, and returns the filename.
func (r *Resolver) DownloadCover(ctx context.Context, workID, coverURL string) (string, error) {
	if r.cfg.Disabled || strings.TrimSpace(coverURL) == "" || r.cfg.CoversDir == "" {
		return "", nil
	}
	u, err := library.CheckCoverURL(strings.TrimSpace(coverURL), r.coverAllowed)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", r.cfg.UserAgent)
	resp, err := r.coverClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cover status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) == 0 || len(data) > maxCoverBytes {
		return "", fmt.Errorf("cover size %d out of range", len(data))
	}
	mime := http.DetectContentType(data)
	ext, ok := coverExtensions[mime]
	if !ok {
		return "", fmt.Errorf("unsupported cover content type %q", mime)
	}
	if err := os.MkdirAll(r.cfg.CoversDir, 0o755); err != nil {
		return "", err
	}
	name := filepath.Base(workID) + ext
	full := filepath.Join(r.cfg.CoversDir, name)
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return "", err
	}
	return name, nil
}
