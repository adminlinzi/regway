package cache

import (
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"regway/internal/config"
)

// 两个后端都必须完整实现 Store 接口。用编译期断言固定下来，防止再次出现
// 「后端实现了方法、接口却漏声明」这类只在调用侧才暴露的接线遗漏。
var (
	_ Store = (*Cache)(nil)
	_ Store = (*s3Store)(nil)
)

func testS3Store() *s3Store {
	return NewS3(config.S3Config{
		Endpoint:        "http://minio:9000",
		Region:          "us-east-1",
		Bucket:          "regway",
		Prefix:          "prod",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "secret",
		UsePathStyle:    true,
	})
}

// ---- 对象键构造 ----

func TestS3BlobKey(t *testing.T) {
	s := testS3Store()
	if got, want := s.blobKey("sha256:abcdef123456"), "prod/blobs/sha256/abcdef123456"; got != want {
		t.Errorf("blobKey = %q, want %q", got, want)
	}
}

// 未配置 prefix 时不应产生前导斜杠，否则对象键会多出一层空目录。
func TestS3BlobKeyNoPrefix(t *testing.T) {
	s := NewS3(config.S3Config{Bucket: "b"})
	if got, want := s.blobKey("sha256:aa11"), "blobs/sha256/aa11"; got != want {
		t.Errorf("blobKey (no prefix) = %q, want %q", got, want)
	}
}

func TestS3ManifestKey(t *testing.T) {
	s := testS3Store()
	// manifest 的 key 含 "/" 与 ":"，必须被 safeName 归一化为合法对象键
	if got, want := s.manifestKey("docker.io/library/busybox:1.38.0"), "prod/manifests/docker.io_library_busybox_1.38.0"; got != want {
		t.Errorf("manifestKey = %q, want %q", got, want)
	}
}

// ---- URL 构造：path-style 与 virtual-hosted-style ----

func TestS3ObjectURLPathStyle(t *testing.T) {
	s := testS3Store() // UsePathStyle = true（MinIO 等自建服务需要）
	got, err := s.objectURL("prod/blobs/sha256/aa")
	if err != nil {
		t.Fatal(err)
	}
	if want := "http://minio:9000/regway/prod/blobs/sha256/aa"; got != want {
		t.Errorf("path-style URL = %q, want %q", got, want)
	}
}

func TestS3ObjectURLVirtualHostedStyle(t *testing.T) {
	s := NewS3(config.S3Config{
		Endpoint: "https://s3.amazonaws.com",
		Bucket:   "regway",
		Region:   "us-east-1",
	})
	got, err := s.objectURL("blobs/sha256/aa")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://regway.s3.amazonaws.com/blobs/sha256/aa"; got != want {
		t.Errorf("virtual-hosted URL = %q, want %q", got, want)
	}
}

func TestS3ObjectURLEmptyEndpoint(t *testing.T) {
	s := NewS3(config.S3Config{})
	if _, err := s.objectURL("x"); err == nil {
		t.Error("empty endpoint should return an error instead of silently building a bad URL")
	}
}

// ---- AWS SigV4 签名 ----

// AWS 官方测试向量（文档 "Deriving a signing key" 示例）。
// 用公开向量校验，可确保纯标准库实现的签名对 AWS S3 / MinIO 等兼容服务确实有效。
func TestDeriveSigningKeyAWSVector(t *testing.T) {
	const (
		secret    = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
		dateStamp = "20120215"
		region    = "us-east-1"
		svc       = "iam"
		wantKey   = "f4780e2d9f65fa895f9c67b32ce1baf0b0d8a43505a000a1a9e090d414db404d"
	)
	got := hex.EncodeToString(deriveSigningKey(secret, dateStamp, region, svc))
	if got != wantKey {
		t.Errorf("signing key = %s\nwant         %s", got, wantKey)
	}
}

// 各维度不同必须产生不同签名，避免「签名写死」导致鉴权形同虚设。
func TestDeriveSigningKeyVariesByInput(t *testing.T) {
	const secret, date, region, svc = "s", "20260101", "us-east-1", "s3"
	base := hex.EncodeToString(deriveSigningKey(secret, date, region, svc))
	cases := map[string]string{
		"different region":  hex.EncodeToString(deriveSigningKey(secret, date, "eu-west-1", svc)),
		"different date":    hex.EncodeToString(deriveSigningKey(secret, "20260102", region, svc)),
		"different service": hex.EncodeToString(deriveSigningKey(secret, date, region, "iam")),
		"different secret":  hex.EncodeToString(deriveSigningKey("other", date, region, svc)),
	}
	for name, got := range cases {
		if got == base {
			t.Errorf("%s should produce a different signing key", name)
		}
	}
}

func TestSignV4AddsAuthorization(t *testing.T) {
	s := testS3Store()
	req, err := http.NewRequest(http.MethodGet, "http://minio:9000/regway/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Amz-Date", "20260101T000000Z")
	req.Header.Set("X-Amz-Content-Sha256", unsignedPayload)
	signV4(req, s.cfg.Region, s.cfg.AccessKeyID, s.cfg.SecretAccessKey)

	auth := req.Header.Get("Authorization")
	if auth == "" {
		t.Fatal("Authorization header was not set")
	}
	for _, want := range []string{"AWS4-HMAC-SHA256", "Credential=", "SignedHeaders=", "Signature=", s.cfg.AccessKeyID} {
		if !strings.Contains(auth, want) {
			t.Errorf("Authorization %q missing %q", auth, want)
		}
	}
	// 签名必须覆盖 host 与 x-amz-* 头，否则 S3 侧会返回 SignatureDoesNotMatch
	if !strings.Contains(auth, "host;x-amz-content-sha256;x-amz-date") {
		t.Errorf("SignedHeaders should cover host and x-amz-*, got %q", auth)
	}
}

// 签名是确定性的（除时间外无随机成分），相同输入必须得到相同结果。
func TestSignV4Deterministic(t *testing.T) {
	s := testS3Store()
	sign := func() string {
		req, _ := http.NewRequest(http.MethodGet, "http://minio:9000/regway/x", nil)
		req.Header.Set("X-Amz-Date", "20260101T000000Z")
		req.Header.Set("X-Amz-Content-Sha256", unsignedPayload)
		signV4(req, s.cfg.Region, s.cfg.AccessKeyID, s.cfg.SecretAccessKey)
		return req.Header.Get("Authorization")
	}
	if a, b := sign(), sign(); a != b {
		t.Errorf("signature not deterministic:\n%s\n%s", a, b)
	}
}

func TestSignV4VariesByDate(t *testing.T) {
	s := testS3Store()
	sign := func(date string) string {
		req, _ := http.NewRequest(http.MethodGet, "http://minio:9000/regway/x", nil)
		req.Header.Set("X-Amz-Date", date)
		req.Header.Set("X-Amz-Content-Sha256", unsignedPayload)
		signV4(req, s.cfg.Region, s.cfg.AccessKeyID, s.cfg.SecretAccessKey)
		return req.Header.Get("Authorization")
	}
	if sign("20260101T000000Z") == sign("20260102T000000Z") {
		t.Error("signature must change when X-Amz-Date changes")
	}
}

// ---- S3 预签名 URL（SigV4 查询参数方式） ----

// 预签名 URL 必须包含完整的 SigV4 查询参数，且 credential 含 region/service/aws4_request。
func TestS3SignPresignedURLStructure(t *testing.T) {
	s := testS3Store() // path-style MinIO
	raw, err := s.objectURL("prod/blobs/sha256/aa")
	if err != nil {
		t.Fatal(err)
	}
	u := s.signPresignedURL(http.MethodGet, raw, time.Hour)
	parsed, err := url.Parse(u)
	if err != nil {
		t.Fatalf("presigned URL not parseable: %v (url=%s)", err, u)
	}
	q := parsed.Query()
	for _, want := range []string{"X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Date", "X-Amz-Expires", "X-Amz-SignedHeaders", "X-Amz-Signature"} {
		if q.Get(want) == "" {
			t.Errorf("presigned URL missing %q (url=%s)", want, u)
		}
	}
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Errorf("X-Amz-Algorithm = %q", q.Get("X-Amz-Algorithm"))
	}
	if q.Get("X-Amz-Expires") != "3600" {
		t.Errorf("X-Amz-Expires = %q, want 3600", q.Get("X-Amz-Expires"))
	}
	if !strings.Contains(q.Get("X-Amz-Credential"), "us-east-1/s3/aws4_request") {
		t.Errorf("X-Amz-Credential = %q, want region/service/aws4_request", q.Get("X-Amz-Credential"))
	}
}

// blob 不存在时 PresignBlobURL 必须返回 ("", false)，绝不生成指向不存在对象的 URL。
func TestS3PresignBlobURLMissing(t *testing.T) {
	s := NewS3(config.S3Config{Endpoint: "http://127.0.0.1:1", Bucket: "b", UsePathStyle: true})
	u, ok := s.PresignBlobURL("sha256:aa", time.Hour)
	if ok || u != "" {
		t.Fatalf("PresignBlobURL on missing blob should return (\"\", false), got (%q, %v)", u, ok)
	}
}
