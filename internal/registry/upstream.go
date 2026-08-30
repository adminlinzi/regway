package registry

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"regway/internal/config"
)

// Upstream 表示一个上游容器镜像仓库（如 Docker Hub、ghcr.io 等）。
// 代理在云端替国内客户端完成上游的 Bearer Token 鉴权握手。
type Upstream struct {
	Name     string
	Registry string // 实际 API 主机，如 registry-1.docker.io
	AuthType string // token(默认) | anonymous | basic
	AuthUser string // 可选：Bearer 换 token 或 Basic 鉴权用户名
	AuthPass string

	client *http.Client
}

type bearerChallenge struct {
	Realm   string
	Service string
	Scope   string
}

type tokenResponse struct {
	Token       string `json:"token"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

type tokenEntry struct {
	token  string
	expire time.Time
}

var (
	tokenMu    sync.Mutex
	tokenCache = map[string]tokenEntry{}
)

// NewUpstream 创建一个上游，并配置可跨重定向保留鉴权头的 HTTP 客户端。
func NewUpstream(name, registry, authType, user, pass string) *Upstream {
	if authType == "" {
		authType = config.AuthTypeToken
	}
	return &Upstream{
		Name:     name,
		Registry: registry,
		AuthType: authType,
		AuthUser: user,
		AuthPass: pass,
		client: &http.Client{
			// 不限制整体超时，避免大镜像层传输被中断；由服务端 WriteTimeout 兜底。
			Transport: &http.Transport{
				ResponseHeaderTimeout: 60 * time.Second,
				TLSHandshakeTimeout:   30 * time.Second,
				IdleConnTimeout:       90 * time.Second,
			},
			// 上游可能返回 307 重定向到 CDN / 签名地址，需保留 Bearer 头。
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 0 {
					if a := via[0].Header.Get("Authorization"); a != "" {
						req.Header.Set("Authorization", a)
					}
				}
				return nil
			},
		},
	}
}

// Do 发起请求；按上游 AuthType 决定鉴权方式：
//   - anonymous：不带任何凭证
//   - basic：直接带 HTTP Basic（适用于 htpasswd 式私有仓库）
//   - token（默认）：遇 401 的 Bearer 挑战时自动换 token 重试
func (u *Upstream) Do(req *http.Request) (*http.Response, error) {
	if u.AuthType == config.AuthTypeBasic && u.AuthUser != "" {
		req.SetBasicAuth(u.AuthUser, u.AuthPass)
	}
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	// 匿名或 Basic 模式：401 即失败，不再重试
	if u.AuthType == config.AuthTypeAnonymous || u.AuthType == config.AuthTypeBasic {
		return resp, nil
	}
	ch := parseChallenge(resp.Header.Get("Www-Authenticate"))
	if ch == nil {
		return resp, nil
	}
	tok, err := u.getToken(ch)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	req2 := req.Clone(req.Context())
	req2.Header.Set("Authorization", "Bearer "+tok)
	return u.client.Do(req2)
}

// getToken 获取并缓存 Bearer token。
func (u *Upstream) getToken(ch *bearerChallenge) (string, error) {
	key := ch.Service + "|" + ch.Scope

	tokenMu.Lock()
	if e, ok := tokenCache[key]; ok && time.Now().Before(e.expire) {
		t := e.token
		tokenMu.Unlock()
		return t, nil
	}
	tokenMu.Unlock()

	q := url.Values{}
	if ch.Service != "" {
		q.Set("service", ch.Service)
	}
	if ch.Scope != "" {
		q.Set("scope", ch.Scope)
	}
	reqURL := ch.Realm
	if len(q) > 0 {
		reqURL += "?" + q.Encode()
	}

	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return "", err
	}
	if u.AuthUser != "" {
		req.SetBasicAuth(u.AuthUser, u.AuthPass)
	}
	req.Header.Set("User-Agent", "regway")

	resp, err := u.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token 端点 %s 返回 %d", ch.Realm, resp.StatusCode)
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", err
	}
	tok := tr.Token
	if tok == "" {
		tok = tr.AccessToken
	}
	exp := time.Duration(tr.ExpiresIn) * time.Second
	if exp <= 0 {
		exp = 60 * time.Second
	}
	tokenMu.Lock()
	tokenCache[key] = tokenEntry{token: tok, expire: time.Now().Add(exp - 10*time.Second)}
	tokenMu.Unlock()
	return tok, nil
}

// parseChallenge 解析 "Bearer realm=\"...\",service=\"...\",scope=\"...\""
func parseChallenge(header string) *bearerChallenge {
	if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return nil
	}
	ch := &bearerChallenge{}
	rest := header[len("Bearer "):]
	for _, part := range strings.Split(rest, ",") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.TrimSpace(kv[0])
		v := strings.Trim(strings.TrimSpace(kv[1]), `"`)
		switch strings.ToLower(k) {
		case "realm":
			ch.Realm = v
		case "service":
			ch.Service = v
		case "scope":
			ch.Scope = v
		}
	}
	if ch.Realm == "" {
		return nil
	}
	return ch
}
