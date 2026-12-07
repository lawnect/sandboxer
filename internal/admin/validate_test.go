package admin

import (
	"strings"
	"testing"
)

func TestNormalizeOrigin(t *testing.T) {
	good := map[string]string{
		"https://Example.com":           "https://example.com",
		"https://example.com:443":       "https://example.com",
		"https://example.com:8443":      "https://example.com:8443",
		"  https://app.example.org  ":   "https://app.example.org",
		"https://[2001:db8::1]:8443":    "https://[2001:db8::1]:8443",
		"https://203.0.113.5":           "https://203.0.113.5",
		"https://xn--bcher-kva.example": "https://xn--bcher-kva.example",
	}
	for in, want := range good {
		got, e := normalizeOrigin("origins[0]", in)
		mustOK(t, e)
		if got != want {
			t.Errorf("normalizeOrigin(%q) = %q, want %q", in, got, want)
		}
	}
	bad := map[string]string{
		"":                          "required",
		"http://example.com":        "origin_scheme",
		"example.com":               "origin_format",
		"https://example.com/path":  "origin_path",
		"https://example.com/":      "origin_path",
		"https://example.com?x=1":   "origin_path",
		"https://example.com#frag":  "origin_path",
		"https://user@example.com":  "origin_path",
		"https://*.example.com":     "origin_wildcard",
		"https://exa mple.com":      "origin_format",
		"https://example.com:0":     "origin_port",
		"https://example.com:70000": "origin_port",
		"https://bücher.example":    "origin_host",
		"https://-bad.example":      "origin_host",
		"https://" + strings.Repeat("a", 300) + ".example": "too_long",
	}
	for in, reason := range bad {
		_, e := normalizeOrigin("origins[0]", in)
		if e == nil || e.Reason != reason {
			t.Errorf("normalizeOrigin(%q) = %v, want reason %s", in, e, reason)
		}
	}
}

func TestNormalizeOriginsRejectsDuplicatesAndEmptyLists(t *testing.T) {
	_, e := normalizeOrigins("origins", nil)
	mustFailWith(t, e, 422, "invalid_value", "required")
	_, e = normalizeOrigins("origins", []string{"https://a.example", "https://A.example:443"})
	mustFailWith(t, e, 422, "invalid_value", "duplicate")
	many := make([]string, maxOrigins+1)
	for i := range many {
		many[i] = "https://h" + strings.Repeat("a", i+1) + ".example"
	}
	_, e = normalizeOrigins("origins", many)
	mustFailWith(t, e, 422, "invalid_value", "too_many")
}

func TestNormalizeCIDR(t *testing.T) {
	good := map[string]string{
		"10.0.0.0/8":          "10.0.0.0/8",
		"10.1.2.3/8":          "10.0.0.0/8",
		"203.0.113.7":         "203.0.113.7/32",
		"2001:db8::1/32":      "2001:db8::/32",
		"::ffff:10.0.0.0/104": "10.0.0.0/8",
		"fd00::/8":            "fd00::/8",
	}
	for in, want := range good {
		got, e := normalizeCIDR("deniedCidrs[0]", in)
		mustOK(t, e)
		if got.String() != want {
			t.Errorf("normalizeCIDR(%q) = %s, want %s", in, got, want)
		}
	}
	bad := map[string]string{
		"":             "required",
		"10.0.0.0/33":  "cidr_invalid",
		"10.0.0/8":     "cidr_invalid",
		"example.com":  "cidr_invalid",
		"fe80::1%eth0": "cidr_invalid",
		"0.0.0.0/0":    "cidr_too_broad",
		"::/0":         "cidr_too_broad",
		"10.0.0.0/-1":  "cidr_invalid",
	}
	for in, reason := range bad {
		_, e := normalizeCIDR("deniedCidrs[0]", in)
		if e == nil || e.Reason != reason {
			t.Errorf("normalizeCIDR(%q) = %v, want reason %s", in, e, reason)
		}
	}
	_, e := normalizeCIDRs("deniedCidrs", []string{"10.0.0.0/8", "10.9.9.9/8"})
	mustFailWith(t, e, 422, "invalid_value", "duplicate")
}

func TestNormalizePorts(t *testing.T) {
	got, e := normalizePorts("allowedPorts", []int{443, 80, 8080})
	mustOK(t, e)
	if len(got) != 3 || got[0] != 80 || got[1] != 443 || got[2] != 8080 {
		t.Fatalf("ports = %v, want sorted [80 443 8080]", got)
	}
	for _, c := range []struct {
		ports  []int
		reason string
	}{
		{nil, "required"},
		{[]int{0}, "port_invalid"},
		{[]int{80, 80}, "duplicate"},
		{[]int{25}, "port_blocked"},
	} {
		_, e := normalizePorts("allowedPorts", c.ports)
		if e == nil || e.Reason != c.reason {
			t.Errorf("normalizePorts(%v) = %v, want reason %s", c.ports, e, c.reason)
		}
	}
	for _, port := range []int{-1, 65536} {
		_, e := normalizePorts("allowedPorts", []int{port})
		mustFailWith(t, e, 422, "invalid_value", "port_invalid")
	}
	for _, port := range []int{25, 445, 465, 587} {
		_, e := normalizePorts("allowedPorts", []int{port})
		mustFailWith(t, e, 422, "invalid_value", "port_blocked")
	}
}

func TestNormalizeProxyURL(t *testing.T) {
	url, address, e := normalizeProxyURL("upstreamProxy.url", " http://Proxy.Example:3128/ ")
	mustOK(t, e)
	if url != "http://proxy.example:3128" || address != "proxy.example:3128" {
		t.Fatalf("got %q %q", url, address)
	}
	for in, reason := range map[string]string{
		"":                                  "required",
		"https://proxy.example:3128":        "proxy_url_scheme",
		"socks5://proxy.example:1080":       "proxy_url_scheme",
		"http://proxy.example":              "proxy_url_port",
		"http://proxy.example:99999":        "proxy_url_port",
		"http://user:pw@proxy.example:3128": "proxy_url_invalid",
		"http://proxy.example:3128/x":       "proxy_url_invalid",
		"proxy.example:3128":                "proxy_url_invalid",
	} {
		_, _, e := normalizeProxyURL("upstreamProxy.url", in)
		if e == nil || e.Reason != reason {
			t.Errorf("normalizeProxyURL(%q) = %v, want reason %s", in, e, reason)
		}
	}
}

func TestCheckProxyCredential(t *testing.T) {
	mustOK(t, checkProxyCredential("u", "alice", false, 10))
	mustOK(t, checkProxyCredential("p", "pa:ss", true, 10))
	mustFailWith(t, checkProxyCredential("u", "a:b", false, 10), 422, "invalid_value", "bad_format")
	mustFailWith(t, checkProxyCredential("p", "a\nb", true, 10), 422, "invalid_value", "bad_format")
	mustFailWith(t, checkProxyCredential("p", strings.Repeat("x", 11), true, 10), 422, "invalid_value", "too_long")
}

func TestHostIDAndNames(t *testing.T) {
	mustOK(t, checkHostID("id", "docs-site"))
	for _, id := range []string{"", "Docs", "-a", "a-", "a_b", "a b", strings.Repeat("a", 64)} {
		if e := checkHostID("id", id); e == nil {
			t.Errorf("checkHostID(%q) accepted", id)
		}
	}
	mustOK(t, checkDisplayName("name", "Docs 사이트"))
	for _, name := range []string{"", " lead", "trail ", "tab\there", strings.Repeat("가", 101)} {
		if e := checkDisplayName("name", name); e == nil {
			t.Errorf("checkDisplayName(%q) accepted", name)
		}
	}
}
