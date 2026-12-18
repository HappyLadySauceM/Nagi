package webpage

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func TestPublicDestinations(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "::1", "::ffff:10.0.0.1", "169.254.169.254", "168.63.129.16", "100.64.0.1", "fc00::1", "2002:7f00:1::", "64:ff9b::7f00:1"} {
		if public(netip.MustParseAddr(addr)) {
			t.Errorf("allowed %s", addr)
		}
	}
	for _, addr := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		if !public(netip.MustParseAddr(addr)) {
			t.Errorf("blocked %s", addr)
		}
	}
	for _, address := range []string{"http://127.0.0.1", "https://[::1]", "file:///etc/hosts", "http://example.org:8080/", "https://user@example.org/"} {
		if _, err := Read(t.Context(), address); err == nil {
			t.Errorf("read %s", address)
		}
	}
}

func TestRedirect(t *testing.T) {
	src, _ := http.NewRequest(http.MethodGet, "https://example.org", nil)
	for _, address := range []string{"http://example.org", "https://example.org:123", "https://user@example.org"} {
		dst, _ := http.NewRequest(http.MethodGet, address, nil)
		if client.CheckRedirect(dst, []*http.Request{src}) == nil {
			t.Errorf("allowed redirect to %s", address)
		}
	}
}

func TestExtract(t *testing.T) {
	got := extract("<title>标题</title><meta name=description content='简介'><nav>导航</nav><script>代码</script><p>正文 <b>内容</b>" + strings.Repeat("字", 2200) + "</p>")
	if !strings.HasPrefix(got, "标题\n简介\n正文 内容") || len([]rune(got)) != 1906 {
		t.Fatalf("unexpected extract %.50s", got)
	}
}
