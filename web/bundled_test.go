//go:build bundled

package web

import (
	"io/fs"
	"testing"
)

func TestBundledRuntime(t *testing.T) {
	assets := Assets("")
	for _, name := range []string{"index.html", "admin/index.html", "chunk-cache.js", "sdk/web.mjs", "sdk/guest-dns.mjs", "sdk/_chunks/core.mjs", "sdk/web-worker.mjs", "sdk/webcpu-worker.mjs", "sdk/unkernel.wasm"} {
		if info, err := fs.Stat(assets, name); err != nil || info.Size() == 0 {
			t.Fatalf("missing bundled asset %q: %v", name, err)
		}
	}
}
