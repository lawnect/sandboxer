//go:build !bundled

package web

import (
	"io/fs"
	"os"
	"path/filepath"
)

func Assets(imageDir string) fs.FS {
	if _, err := os.Stat("web/dist/index.html"); err == nil {
		return os.DirFS("web/dist")
	}
	return os.DirFS(filepath.Join(imageDir, "web"))
}
