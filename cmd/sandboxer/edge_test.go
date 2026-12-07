package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawnect/sandboxer/internal/tlsmode"
)

func TestCheckTLSFlagsRefusesFlagsOfOtherMethods(t *testing.T) {
	set := func(names ...string) map[string]bool {
		m := map[string]bool{}
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	cases := []struct {
		mode    tlsmode.Mode
		flags   map[string]bool
		wantErr string // 비면 통과
	}{
		{tlsmode.Proxy, set("listen", "trusted-proxies", "data-dir", "public-url"), ""},
		{tlsmode.Proxy, set("acme-email"), "--acme-email"},
		{tlsmode.Proxy, set("https-listen", "http-listen"), "--http-listen, --https-listen"},
		{tlsmode.Proxy, set("tls-cert", "tls-key"), "--tls-cert, --tls-key"},
		{tlsmode.ACME, set("acme-email", "acme-directory", "acme-ca-file", "https-listen", "http-listen", "admin-listen", "admin-host"), ""},
		{tlsmode.ACME, set("listen"), "--listen"},
		{tlsmode.ACME, set("trusted-proxies"), "--trusted-proxies"},
		{tlsmode.ACME, set("tls-cert"), "--tls-cert"},
		{tlsmode.Files, set("tls-cert", "tls-key", "https-listen", "http-listen"), ""},
		{tlsmode.Files, set("acme-directory"), "--acme-directory"},
		{tlsmode.Files, set("listen", "trusted-proxies"), "--listen, --trusted-proxies"},
	}
	for _, c := range cases {
		err := checkTLSFlags(c.mode, c.flags)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s %v: %v", c.mode, c.flags, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "--tls="+string(c.mode))):
			t.Errorf("%s %v: error = %v, want mention of %s", c.mode, c.flags, err, c.wantErr)
		}
	}
}

func baseConfig(t *testing.T, mode tlsmode.Mode) serveConfig {
	t.Helper()
	return serveConfig{
		dataDir: t.TempDir(), publicURL: "https://sandbox.example.com", listen: "127.0.0.1:8080", adminListen: "127.0.0.1:8081",
		tls: tlsSettings{mode: mode, httpsListen: ":443", httpListen: ":80"},
	}
}

func TestNewEdgeProxy(t *testing.T) {
	c := baseConfig(t, tlsmode.Proxy)
	e, err := newEdge(c)
	if err != nil {
		t.Fatal(err)
	}
	if !e.trust.IsLoopbackOnly() || e.creds != nil || e.adminTLS != nil {
		t.Errorf("default proxy edge = %+v", e)
	}
	c.tls.trustedProxies = "172.29.84.2, 10.0.0.0/8"
	e, err = newEdge(c)
	if err != nil {
		t.Fatal(err)
	}
	if e.trust.String() != "172.29.84.2/32,10.0.0.0/8" {
		t.Errorf("trust = %s", e.trust)
	}
	// 잘못된 CIDR은 시작할 때 거절하고, 어느 값이 문제인지 알려 준다.
	for _, bad := range []string{"10.0.0.0/33", "proxy.internal", "10.0.0.0/8,,bogus"} {
		c.tls.trustedProxies = bad
		if _, err := newEdge(c); err == nil || !strings.Contains(err.Error(), "--trusted-proxies") {
			t.Errorf("newEdge(%q) = %v", bad, err)
		}
	}
}

func TestRunServeRefusesBadTrustedProxiesBeforeOpeningAnything(t *testing.T) {
	c := baseConfig(t, tlsmode.Proxy)
	c.tls.trustedProxies = "not-a-cidr"
	err := runServe(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "not-a-cidr") {
		t.Fatalf("runServe = %v", err)
	}
}

func TestNewEdgeDirect(t *testing.T) {
	c := baseConfig(t, tlsmode.ACME)
	c.adminHost = "console.example.com,localhost"
	c.adminListen = "0.0.0.0:8443"
	e, err := newEdge(c)
	if err != nil {
		t.Fatal(err)
	}
	// 직접 TLS에서는 아무 머리글도 믿지 않는다.
	if e.trust.String() != "none" || e.creds == nil {
		t.Fatalf("edge = %+v", e)
	}
	// 관리 리스너가 루프백이 아니면 TLS를 쓴다.
	if e.adminTLS == nil {
		t.Error("a non-loopback admin listener must speak TLS")
	}
	// 80번 리스너: 공개 이름은 공개 주소로, 콘솔 이름은 콘솔 포트로, 낯선 이름도 공개 주소로.
	for host, want := range map[string]string{
		"sandbox.example.com": "https://sandbox.example.com/x",
		"console.example.com": "https://console.example.com:8443/x",
		"evil.example.org":    "https://sandbox.example.com/x",
	} {
		r := httptest.NewRequest("GET", "/x", nil)
		r.Host = host
		w := httptest.NewRecorder()
		e.redirect.ServeHTTP(w, r)
		if w.Code != 308 || w.Header().Get("Location") != want {
			t.Errorf("redirect for %s = %d %s, want %s", host, w.Code, w.Header().Get("Location"), want)
		}
	}
	// 루프백 관리 리스너는 평문 그대로다.
	c.adminListen = "127.0.0.1:8081"
	if e, err = newEdge(c); err != nil || e.adminTLS != nil {
		t.Errorf("loopback admin: tls=%v err=%v", e != nil && e.adminTLS != nil, err)
	}
	// 공개 주소가 https가 아니면 거절한다.
	c.publicURL = "http://sandbox.example.com"
	if _, err := newEdge(c); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Errorf("http public URL = %v", err)
	}
	// IP 주소나 localhost에는 ACME가 인증서를 주지 않는다.
	for _, u := range []string{"https://127.0.0.1", "https://localhost", "https://192.0.2.5:8443"} {
		c.publicURL = u
		if _, err := newEdge(c); err == nil || !strings.Contains(err.Error(), "DNS name") {
			t.Errorf("acme with %s = %v", u, err)
		}
	}
}

func TestNewEdgeFilesNeedsBothFiles(t *testing.T) {
	c := baseConfig(t, tlsmode.Files)
	if _, err := newEdge(c); err == nil || !strings.Contains(err.Error(), "--tls-cert") {
		t.Errorf("files without paths = %v", err)
	}
	c.tls.certFile = "/nonexistent/tls.crt"
	c.tls.keyFile = "/nonexistent/tls.key"
	if _, err := newEdge(c); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("files with missing paths = %v", err)
	}
}

func TestIsLoopbackListen(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8081": true, "[::1]:8081": true, "localhost:8081": true, "127.1.2.3:1": true,
		":8081": false, "0.0.0.0:8081": false, "[::]:8081": false, "10.0.0.5:8081": false, "admin.example.com:8081": false, "garbage": false,
	} {
		if got := isLoopbackListen(addr); got != want {
			t.Errorf("isLoopbackListen(%q) = %v", addr, got)
		}
	}
}
