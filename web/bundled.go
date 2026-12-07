//go:build bundled

package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distribution embed.FS

func Assets(_ string) fs.FS {
	files, err := fs.Sub(distribution, "dist")
	if err != nil {
		panic(err)
	}
	return files
}
