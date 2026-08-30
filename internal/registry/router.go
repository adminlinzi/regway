package registry

import (
	"fmt"
	"strings"

	"regway/internal/config"
)

// Router 负责把「镜像仓库路径」解析到具体的上游与上游仓库名。
//
// 路由规则（内嵌域名默认路由 + 配置可覆盖）：
//   - 路径首个分段含 "." 或命中已配置上游  -> 视为注册域，其余为上游仓库名。
//   - 否则视为 Docker Hub：单段补 "library/"，多段原样。
type Router struct {
	upstreams map[string]*Upstream // key: 注册域(name)
	dockerHub *Upstream
}

// NewRouter 以内置默认列表打底，再用用户配置覆盖 / 追加。
func NewRouter(cfgs []config.UpstreamConfig) *Router {
	all := map[string]config.UpstreamConfig{}
	for _, d := range config.DefaultUpstreams() {
		all[d.Name] = d
	}
	for _, u := range cfgs {
		all[u.Name] = u
	}

	r := &Router{upstreams: map[string]*Upstream{}}
	for name, u := range all {
		up := NewUpstream(u.Name, u.Registry, u.AuthType, u.AuthUser, u.AuthPass)
		r.upstreams[name] = up
		if name == "docker.io" {
			r.dockerHub = up
		}
	}
	if r.dockerHub == nil {
		r.dockerHub = r.upstreams["docker.io"]
	}
	return r
}

func (r *Router) lookup(host string) *Upstream {
	if up, ok := r.upstreams[host]; ok {
		return up
	}
	return nil
}

// Resolve 把仓库路径（/v2/ 之后部分）解析为上游与上游仓库名。
//
// 安全约束：仅允许命中内置 / 已配置上游的注册域。对未知且含点的主机
// 一律返回 error 拒绝代理，不再做 best-effort 转发。该限制用于消除
// 「开放代理 / SSRF 跳板」风险——否则攻击者可借未知主机让本服务代为
// 访问任意 HTTPS 端点（如云厂商元数据服务 169.254.169.254、内网服务等）。
func (r *Router) Resolve(repo string) (*Upstream, string, error) {
	parts := strings.SplitN(repo, "/", 2)
	first := parts[0]
	rest := ""
	if len(parts) > 1 {
		rest = parts[1]
	}

	if up := r.lookup(first); up != nil {
		return up, rest, nil
	}

	if strings.Contains(first, ".") {
		// 未知注册域：拒绝，避免开放代理 / SSRF
		return nil, "", fmt.Errorf("未知注册域，拒绝代理: %s", first)
	}

	// Docker Hub
	if rest == "" {
		return r.dockerHub, "library/" + first, nil
	}
	return r.dockerHub, repo, nil
}
