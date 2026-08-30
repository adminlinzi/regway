package cache

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBlobCache(t *testing.T) {
	dir := t.TempDir()
	c := New(true, dir, 10)

	digest := "sha256:abc123"
	var sink bytes.Buffer
	src := bytes.NewReader([]byte("hello blob"))
	if _, err := c.PutBlobStream(digest, src, &sink); err != nil {
		t.Fatal(err)
	}
	if sink.String() != "hello blob" {
		t.Fatalf("client received %q", sink.String())
	}

	path, ok := c.HasBlob(digest)
	if !ok {
		t.Fatal("blob not found in cache")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "hello blob" {
		t.Fatalf("cached file = %q (err=%v)", string(data), err)
	}
}

func TestBlobCacheInvalidDigestPassthrough(t *testing.T) {
	// 非法 digest 无法缓存，但仍应把数据透传给客户端（不写盘、不穿越）
	dir := t.TempDir()
	c := New(true, dir, 10)
	var sink bytes.Buffer
	src := bytes.NewReader([]byte("data"))
	if _, err := c.PutBlobStream("not-a-digest", src, &sink); err != nil {
		t.Fatal(err)
	}
	if sink.String() != "data" {
		t.Fatalf("client should still receive data, got %q", sink.String())
	}
}

func TestIsValidDigest(t *testing.T) {
	valid := []string{
		"sha256:abc123",
		"sha256:" + strings.Repeat("a", 64),
		"sha512:" + strings.Repeat("a", 128),
	}
	invalid := []string{
		"",
		"not-a-digest",
		"sha256:../../etc/passwd",
		"sha256:..",
		"/../etc/passwd",
		"SHA256:abc",
		"sha256:",
		":abc",
	}
	for _, d := range valid {
		if !IsValidDigest(d) {
			t.Errorf("IsValidDigest(%q) = false, want true", d)
		}
	}
	for _, d := range invalid {
		if IsValidDigest(d) {
			t.Errorf("IsValidDigest(%q) = true, want false", d)
		}
	}
}

func TestBlobPathTraversalRejected(t *testing.T) {
	dir := t.TempDir()
	c := New(true, dir, 10)
	evil := "sha256:../../../../etc/passwd"
	if _, err := c.blobPath(evil); err == nil {
		t.Fatal("blobPath should reject traversal digest")
	}
	// 即使绕过正则，insidedir 兜底也必须拦截
	if _, err := c.blobPath("sha256:.."); err == nil {
		t.Fatal("blobPath should reject '..' digest")
	}
}

func TestManifestCacheTTL(t *testing.T) {
	dir := t.TempDir()
	c := New(true, dir, 10)
	key := "docker.io/library/busybox:1.38.0"

	// 过期 -> 不应命中
	c.PutManifest(key, []byte("body-expired"), map[string]string{"Content-Type": "application/json"}, -1)
	if _, _, ok := c.GetManifest(key); ok {
		t.Fatal("expired manifest should not be returned")
	}

	// 未过期 -> 命中且头被保留
	c.PutManifest(key, []byte("body-ok"), map[string]string{"Content-Type": "application/json", "Docker-Content-Digest": "sha256:x"}, 60)
	data, headers, ok := c.GetManifest(key)
	if !ok {
		t.Fatal("manifest should be cached")
	}
	if string(data) != "body-ok" {
		t.Fatalf("body = %q", string(data))
	}
	if headers["Content-Type"] != "application/json" || headers["Docker-Content-Digest"] != "sha256:x" {
		t.Fatalf("headers lost: %v", headers)
	}
}

func TestEnforceQuota(t *testing.T) {
	dir := t.TempDir()
	c := New(true, dir, 1) // 1MB 上限

	for i := 0; i < 5; i++ {
		d := "sha256:" + string(rune('a'+i)) + "blob"
		// 每个 300KB，共 1.5MB，触发 LRU 淘汰
		_, _ = c.PutBlobStream(d, bytes.NewReader(bytes.Repeat([]byte("x"), 300000)), io.Discard)
	}
	c.enforceQuota() // 同步再执行一次，便于断言

	entries, err := os.ReadDir(filepath.Join(dir, "blobs", "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 4 {
		t.Fatalf("expected LRU eviction, still %d blobs", len(entries))
	}
}
