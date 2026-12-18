// Package webpage reads bounded text from public web pages.
// Package webpage 从公开网页读取限长文本。
package webpage

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const maxBody = 2 << 20

var unavailable = errors.New("public page unavailable")

var reserved = []netip.Prefix{
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/3"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && ip.As16()[0]>>5 != 1 {
		return false
	}
	for _, prefix := range reserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func allowed(u *url.URL) bool {
	return u.User == nil && u.Hostname() != "" && !strings.Contains(u.Host, "%") &&
		(u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") || u.Scheme == "http" && (u.Port() == "" || u.Port() == "80"))
}

// Dial only validated addresses, without a second DNS lookup or environment proxy.
// 每次连接仅使用已校验的地址，避免再次解析域名或经环境代理转发。
func dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, unavailable
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, unavailable
	}
	for _, ip := range ips {
		if !public(ip) {
			continue
		}
		c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
	}
	return nil, unavailable
}

var client = &http.Client{
	Timeout:   7 * time.Second,
	Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 || !allowed(req.URL) || via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return unavailable
		}
		req.Header.Del("Referer")
		return nil
	},
}

// Read retrieves the title and a short extract, without cookies or scripts.
// Read 读取标题和简短正文，不携带登录信息，不运行脚本。
func Read(ctx context.Context, address string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil || !allowed(req.URL) {
		return "", unavailable
	}
	req.Header.Set("Accept", "text/html, text/plain")
	res, err := client.Do(req)
	if err != nil {
		return "", unavailable
	}
	defer res.Body.Close()
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != http.StatusOK || (kind != "text/html" && kind != "text/plain") || res.ContentLength > maxBody {
		return "", unavailable
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(raw) > maxBody || !utf8.Valid(raw) {
		return "", unavailable
	}
	var text string
	if kind == "text/html" {
		text = extract(string(raw))
	} else {
		text = compact(string(raw), 2400)
	}
	if text == "" {
		return "", unavailable
	}
	return text, nil
}

func compact(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n])
	}
	return s
}

func extract(raw string) string {
	root, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return ""
	}
	var title, description string
	var body, paragraphs strings.Builder
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, paragraph bool) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "style", "script", "noscript", "template", "nav", "header", "footer", "aside", "form", "svg", "iframe":
				return
			case "title":
				if title == "" && n.FirstChild != nil {
					title = compact(n.FirstChild.Data, 200)
				}
				return
			case "meta":
				var name, value string
				for _, attr := range n.Attr {
					switch attr.Key {
					case "name":
						name = attr.Val
					case "content":
						value = attr.Val
					}
				}
				if strings.EqualFold(name, "description") {
					description = compact(value, 300)
				}
				return
			case "p", "h1", "h2", "h3", "blockquote":
				paragraph = true
			}
		}
		if n.Type == html.TextNode {
			body.WriteString(n.Data)
			body.WriteByte(' ')
			if paragraph {
				paragraphs.WriteString(n.Data)
				paragraphs.WriteByte(' ')
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child, paragraph)
		}
	}
	walk(root, false)
	text := compact(paragraphs.String(), 1900)
	if utf8.RuneCountInString(text) < 40 {
		text = compact(body.String(), 1900)
	}
	return strings.TrimSpace(title + "\n" + description + "\n" + text)
}
