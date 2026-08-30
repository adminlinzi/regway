package registry

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"regway/internal/config"
)

func TestParseChallenge(t *testing.T) {
	h := `Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/busybox:pull"`
	ch := parseChallenge(h)
	if ch == nil {
		t.Fatal("expected non-nil challenge")
	}
	if ch.Realm != "https://auth.docker.io/token" {
		t.Errorf("realm = %q", ch.Realm)
	}
	if ch.Service != "registry.docker.io" {
		t.Errorf("service = %q", ch.Service)
	}
	if ch.Scope != "repository:library/busybox:pull" {
		t.Errorf("scope = %q", ch.Scope)
	}
}

func TestParseChallengeNonBearer(t *testing.T) {
	if parseChallenge(`Basic realm="x"`) != nil {
		t.Error("non-bearer challenge should return nil")
	}
	if parseChallenge("") != nil {
		t.Error("empty challenge should return nil")
	}
}

// C 项（鉴权三态）：anonymous 上游发起请求时不得携带任何 Authorization 头，
// 且上游返回 401 时直接放行（不重试）。
func TestUpstreamAuthAnonymous(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	up := NewUpstream("test", "example.com", config.AuthTypeAnonymous, "", "")
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v2/x/manifests/y", nil)
	resp, err := up.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous upstream 401 should pass through, got %d", resp.StatusCode)
	}
	if gotAuth != "" {
		t.Errorf("anonymous must send NO Authorization, got %q", gotAuth)
	}
}

// C 项：basic 上游发起请求时必须带上 HTTP Basic 凭证。
func TestUpstreamAuthBasic(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	up := NewUpstream("test", "example.com", config.AuthTypeBasic, "alice", "secret")
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v2/x/manifests/y", nil)
	resp, err := up.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("basic upstream status = %d, want 200", resp.StatusCode)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:secret"))
	if gotAuth != want {
		t.Errorf("basic auth header = %q, want %q", gotAuth, want)
	}
}

// C 项：token 上游遇 401 Bearer 挑战时自动换 token 重试，并重放 Bearer 凭证。
func TestUpstreamAuthToken(t *testing.T) {
	var secondAuth string
	var tokenHits int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			tokenHits++
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"token":"t-xyz"}`))
			return
		}
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("Www-Authenticate",
				`Bearer realm="`+srv.URL+`/token",service="svc",scope="scp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		secondAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	up := NewUpstream("test", "example.com", config.AuthTypeToken, "", "")
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v2/x/manifests/y", nil)
	resp, err := up.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("token upstream status = %d, want 200", resp.StatusCode)
	}
	if tokenHits != 1 {
		t.Errorf("token endpoint hit %d times, want 1", tokenHits)
	}
	if secondAuth != "Bearer t-xyz" {
		t.Errorf("retry auth = %q, want %q", secondAuth, "Bearer t-xyz")
	}
}
