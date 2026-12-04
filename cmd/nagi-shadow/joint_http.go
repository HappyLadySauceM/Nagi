package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/application"
)

const (
	jointModel          = "group/hy4-flash"
	jointTimeout        = 15 * time.Second
	jointMaxTokens      = 2048
	jointDestinationSHA = "b01c45881d7a80f295ff125f3d89b8105497c30a3b438cec6e113b65629d47bf"
)

func jointPayload(req application.RelationShadowModelRequest) []byte {
	body, _ := json.Marshal(struct {
		Model       string              `json:"model"`
		Reasoning   string              `json:"reasoning_effort"`
		Temperature int                 `json:"temperature"`
		MaxTokens   int                 `json:"max_tokens"`
		Messages    []map[string]string `json:"messages"`
	}{jointModel, "no_think", 0, jointMaxTokens, []map[string]string{{"role": "system", "content": req.SystemPrompt + "\nJSON Schema: " + string(req.ResponseSchema)}, {"role": "user", "content": req.UserPrompt}}})
	return body
}

type jointUsage struct {
	Input  *int     `json:"prompt_tokens"`
	Output *int     `json:"completion_tokens"`
	Cost   *float64 `json:"cost_usd"`
}

type jointHTTP struct {
	Client   *http.Client
	Endpoint string
	Key      string
}

func loadJointHTTP(ctx context.Context, configPath string) (jointHTTP, error) {
	invalid := errors.New("designated HY4 route unavailable or changed")
	f, err := os.Open(configPath)
	if err != nil {
		return jointHTTP{}, invalid
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 32<<10))
	if err != nil || len(raw) == 32<<10 {
		return jointHTTP{}, invalid
	}
	lines := strings.FieldsFunc(strings.TrimPrefix(string(raw), "\ufeff"), func(c rune) bool { return c == '\n' || c == '\r' })
	var entry []string
	for _, line := range lines {
		if s := strings.TrimSpace(line); s != "" {
			entry = append(entry, s)
		}
		if len(entry) == 3 {
			break
		}
	}
	if len(entry) != 3 || strings.ContainsAny(entry[2], " \t") {
		return jointHTTP{}, invalid
	}
	model := entry[0]
	if _, value, ok := strings.Cut(model, "："); ok {
		model = strings.TrimSpace(value)
	}
	if model != jointModel {
		return jointHTTP{}, invalid
	}
	endpoint := strings.TrimRight(entry[1], "/") + "/v1/chat/completions"
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || jointSHA([]byte(endpoint)) != jointDestinationSHA {
		return jointHTTP{}, invalid
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", u.Hostname())
	if err != nil || len(ips) == 0 {
		return jointHTTP{}, invalid
	}
	allowed := netip.MustParsePrefix("100.64.0.0/10")
	for _, ip := range ips {
		if !allowed.Contains(ip.Unmap()) {
			return jointHTTP{}, invalid
		}
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	dial := &net.Dialer{}
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial.DialContext(ctx, "tcp4", net.JoinHostPort(ips[0].String(), port))
	}}
	return jointHTTP{&http.Client{Transport: tr, Timeout: jointTimeout, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}, endpoint, entry[2]}, nil
}

func (h jointHTTP) call(ctx context.Context, payload []byte, audit *jointRow) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("invalid HY4 request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.Key)
	audit.Attempts++
	res, err := h.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("HY4 transport error")
	}
	defer res.Body.Close()
	audit.HTTP = res.StatusCode
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("HY4 response read error")
	}
	if len(raw) > 64<<10 {
		return nil, errors.New("HY4 response too large")
	}
	audit.ResponseSHA = jointSHA(raw)
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("HY4 HTTP failure")
	}
	var wire struct {
		Model   string     `json:"model"`
		Usage   jointUsage `json:"usage"`
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &wire) != nil || len(wire.Choices) != 1 {
		return nil, errors.New("invalid HY4 envelope")
	}
	if wire.Model == "hy4-flash-free" || wire.Model == jointModel {
		audit.ReturnedModel = wire.Model
	}
	audit.Usage = wire.Usage
	if audit.Usage.Input != nil && *audit.Usage.Input < 0 {
		audit.Usage.Input = nil
	}
	if audit.Usage.Output != nil && *audit.Usage.Output < 0 {
		audit.Usage.Output = nil
	}
	if audit.Usage.Cost != nil && *audit.Usage.Cost < 0 {
		audit.Usage.Cost = nil
	}
	choice := wire.Choices[0]
	switch choice.Finish {
	case "stop", "length", "content_filter", "tool_calls":
		audit.Finish = choice.Finish
	default:
		audit.Finish = "other"
	}
	if choice.Finish == "length" {
		return nil, errors.New("HY4 output truncated")
	}
	if choice.Finish != "stop" || strings.Contains(choice.Message.Content, h.Key) {
		return nil, errors.New("HY4 response rejected")
	}
	return []byte(choice.Message.Content), nil
}
