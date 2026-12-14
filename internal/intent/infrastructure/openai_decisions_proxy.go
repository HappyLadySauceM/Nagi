package infrastructure

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"golang.org/x/net/http/httpproxy"
)

const decisionsProxyTimeout = 5 * time.Second

var errDecisionsProxyConfig = errors.New("openai decisions: invalid HTTPS proxy configuration")

// dialOpenAIDecisions creates the tunnel before the destination TLS handshake and request guard.
// dialOpenAIDecisions 在目标 TLS 握手和请求授权守卫之前建立隧道。
func dialOpenAIDecisions(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error),
	destination *url.URL, network, addr string) (_ net.Conn, err error) {
	if network != "tcp" || addr != "api.openai.com:443" {
		return nil, errors.New("openai decisions: unexpected destination")
	}
	config := httpproxy.FromEnvironment()
	if value := os.Getenv("HTTPS_PROXY"); value != "" {
		config.HTTPSProxy = value
	}
	if value := os.Getenv("NO_PROXY"); value != "" {
		config.NoProxy = value
	}
	proxy, err := config.ProxyFunc()(destination)
	if err != nil {
		return nil, errDecisionsProxyConfig
	}
	if proxy == nil {
		if config.HTTPSProxy != "" {
			// The standard proxy selector also returns nil for malformed proxy URLs.
			// 标准代理选择器遇到畸形代理 URL 时也会返回 nil。
			config.NoProxy = ""
			if candidate, err := config.ProxyFunc()(destination); err != nil || candidate == nil {
				return nil, errDecisionsProxyConfig
			}
		}
		return dial(ctx, network, addr)
	}
	if (proxy.Scheme != "http" && proxy.Scheme != "https") || proxy.Hostname() == "" || proxy.User != nil ||
		proxy.RawQuery != "" || proxy.ForceQuery || proxy.Fragment != "" || (proxy.EscapedPath() != "" && proxy.EscapedPath() != "/") {
		return nil, errDecisionsProxyConfig
	}
	port := proxy.Port()
	if port == "" {
		port = "80"
		if proxy.Scheme == "https" {
			port = "443"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, decisionsProxyTimeout)
	defer cancel()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	conn, err := dial(ctx, "tcp", net.JoinHostPort(proxy.Hostname(), port))
	if err != nil {
		return nil, errors.New("openai decisions: proxy dial failed")
	}
	tunneled := false
	defer func() {
		if !tunneled {
			_ = conn.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, errors.New("openai decisions: proxy deadline failed")
	}
	var tunnel net.Conn = conn
	if proxy.Scheme == "https" {
		proxyTLS := tls.Client(conn, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: proxy.Hostname()})
		if err := proxyTLS.HandshakeContext(ctx); err != nil {
			return nil, errors.New("openai decisions: proxy TLS failed")
		}
		tunnel = proxyTLS
	}
	if _, err := fmt.Fprintf(tunnel, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr); err != nil {
		return nil, errors.New("openai decisions: proxy CONNECT write failed")
	}
	reader := bufio.NewReader(io.LimitReader(tunnel, 64<<10))
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil || response.StatusCode != http.StatusOK || reader.Buffered() != 0 {
		return nil, errors.New("openai decisions: proxy CONNECT denied")
	}
	if !stop() {
		return nil, ctx.Err()
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, errors.New("openai decisions: proxy deadline reset failed")
	}
	tunneled = true
	return tunnel, nil
}
