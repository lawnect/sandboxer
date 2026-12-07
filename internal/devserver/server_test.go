package devserver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 이미지 요청 기록이 보낸 본문 바이트와 상태를 그대로 센다.
func TestCountingWriterCountsRangeResponse(t *testing.T) {
	dir := t.TempDir()
	body := strings.Repeat("0123456789", 100)
	path := filepath.Join(dir, "image.erofs")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "/image/image.erofs", nil)
	request.Header.Set("Range", "bytes=10-109")
	recorder := httptest.NewRecorder()
	counted := &countingWriter{ResponseWriter: recorder, status: 200}
	http.ServeFile(counted, request, path)
	if counted.status != http.StatusPartialContent || counted.bytes != 100 {
		t.Fatalf("status %d bytes %d", counted.status, counted.bytes)
	}
	if recorder.Body.Len() != 100 {
		t.Fatal(recorder.Body.Len())
	}
}

// 서비스 워커 등록에 쓰는 Trusted Types 정책 이름이 CSP에 있어야 하고, 정책은 인라인 코드를 열지 않는다.
func TestPolicyAllowsOnlyNamedTrustedTypes(t *testing.T) {
	for _, want := range []string{"sandboxer-workers", "sandboxer-chunk-cache", "svelte-trusted-html", "require-trusted-types-for 'script'", "worker-src 'self'"} {
		if !strings.Contains(policy, want) {
			t.Errorf("policy lacks %q", want)
		}
	}
	// 'wasm-unsafe-eval'은 게스트 WebAssembly에 필요해서 있다. 따옴표까지 맞춰 일반 eval·인라인 허용과 구별한다.
	for _, bad := range []string{"'unsafe-inline'", "'unsafe-eval'", "allow-duplicates", " *"} {
		if strings.Contains(policy, bad) {
			t.Errorf("policy contains %q", bad)
		}
	}
	if !strings.Contains(policy, "'wasm-unsafe-eval'") {
		t.Error("policy lacks wasm-unsafe-eval for the guest")
	}
}
