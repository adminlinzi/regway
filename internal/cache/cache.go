// Package cache 实现镜像层(blob)与 manifest 的本地磁盘缓存，
// 并在超出容量时按「最近最少访问(LRU)」淘汰。
package cache

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Cache 封装磁盘缓存。
type Cache struct {
	enabled bool
	dir     string
	maxSize int64 // 字节

	quotaMu sync.Mutex
}

// New 创建缓存实例，enabled 为 false 时所有读写均短路返回。
func New(enabled bool, dir string, maxSizeMB int64) *Cache {
	if dir == "" {
		dir = "./cache"
	}
	if enabled {
		_ = os.MkdirAll(filepath.Join(dir, "blobs"), 0o755)
		_ = os.MkdirAll(filepath.Join(dir, "manifests"), 0o755)
	}
	return &Cache{
		enabled: enabled,
		dir:     dir,
		maxSize: maxSizeMB * 1024 * 1024,
	}
}

// Enabled 返回缓存是否启用。
func (c *Cache) Enabled() bool { return c.enabled }

// reDigest 校验 OCI digest 格式：<algorithm>:<encoded>。
// encoded 仅允许字母、数字及 = _ -，从而天然排除 "/" 与 ".."，
// 从根本上杜绝把 digest 当作路径穿越载体的可能。
var reDigest = regexp.MustCompile(`^[a-z0-9]+:[a-zA-Z0-9=_-]+$`)

// IsValidDigest 校验 digest 字符串是否符合 OCI 规范。
// 该函数同时被传输层（proxy.handleBlob）与缓存层（blobPath）复用，
// 任何非法 digest 都将被拒绝，避免脏数据写入与本地路径穿越。
func IsValidDigest(digest string) bool {
	return reDigest.MatchString(digest)
}

// insideDir 判断 target 是否严格位于 base 目录内（含 base 自身），
// 用于路径穿越的兜底校验，防止 "../" 逃逸出缓存根目录。
func insideDir(base, target string) bool {
	absBase, err := filepath.Abs(base)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (c *Cache) blobPath(digest string) (string, error) {
	if !IsValidDigest(digest) {
		return "", fmt.Errorf("非法 digest: %s", digest)
	}
	parts := strings.SplitN(digest, ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("非法 digest: %s", digest)
	}
	p := filepath.Join(c.dir, "blobs", parts[0], parts[1])
	// 防御兜底：最终路径必须严格位于缓存目录内
	if !insideDir(c.dir, p) {
		return "", fmt.Errorf("digest 越界: %s", digest)
	}
	return p, nil
}

func safeName(s string) string {
	r := strings.NewReplacer("/", "_", ":", "_", " ", "_")
	return r.Replace(s)
}

func (c *Cache) manifestPath(key string) string {
	return filepath.Join(c.dir, "manifests", safeName(key))
}

// HasBlob 若 digest 对应的 blob 已缓存则返回其路径。
func (c *Cache) HasBlob(digest string) (string, bool) {
	p, err := c.blobPath(digest)
	if err != nil {
		return "", false
	}
	if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
		return p, true
	}
	return "", false
}

// BumpAccess 更新文件访问时间，用于 LRU 统计。
func (c *Cache) BumpAccess(digest string) {
	p, err := c.blobPath(digest)
	if err != nil {
		return
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now)
}

// PutBlobStream 将 src 同时写入客户端 dst 与磁盘缓存（best-effort）。
// 即便缓存写入失败，也保证客户端收到完整数据。返回实际透传给客户端的字节数。
func (c *Cache) PutBlobStream(digest string, src io.Reader, dst io.Writer) (int64, error) {
	p, err := c.blobPath(digest)
	if err != nil {
		// digest 非法，无法缓存，仅透传
		n, copyErr := io.Copy(dst, src)
		return n, copyErr
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		n, _ := io.Copy(dst, src)
		return n, nil
	}
	tmp := p + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		n, _ := io.Copy(dst, src)
		return n, nil
	}
	defer os.Remove(tmp)

	tw := &teeWriter{dst: dst, file: f}
	if _, err := io.Copy(tw, src); err != nil {
		_ = f.Close()
		return tw.count, err
	}
	if err := f.Close(); err != nil {
		return tw.count, err
	}
	if err := os.Rename(tmp, p); err != nil {
		return tw.count, err
	}
	go c.enforceQuota()
	return tw.count, nil
}

// manifestMeta 是 manifest 缓存的元数据。
type manifestMeta struct {
	Expiry  int64             `json:"expiry"`
	Headers map[string]string `json:"headers"`
}

// PutManifest 写入 manifest 内容及其响应头，ttlMin 分钟后过期。
func (c *Cache) PutManifest(key string, body []byte, headers map[string]string, ttlMin int) {
	p := c.manifestPath(key)
	_ = os.WriteFile(p, body, 0o644)
	meta := manifestMeta{
		Expiry:  time.Now().Add(time.Duration(ttlMin) * time.Minute).Unix(),
		Headers: headers,
	}
	b, _ := json.Marshal(meta)
	_ = os.WriteFile(p+".meta", b, 0o644)
}

// GetManifest 若命中且未过期则返回内容。
func (c *Cache) GetManifest(key string) ([]byte, map[string]string, bool) {
	p := c.manifestPath(key)
	metaP := p + ".meta"
	b, err := os.ReadFile(metaP)
	if err != nil {
		return nil, nil, false
	}
	var meta manifestMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, nil, false
	}
	if time.Now().Unix() > meta.Expiry {
		_ = os.Remove(p)
		_ = os.Remove(metaP)
		return nil, nil, false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, nil, false
	}
	return data, meta.Headers, true
}

// enforceQuota 当总缓存超过 90% 上限时，淘汰最久未访问的 blob。
func (c *Cache) enforceQuota() {
	if !c.quotaMu.TryLock() {
		return // 已有淘汰任务在跑
	}
	defer c.quotaMu.Unlock()

	if c.maxSize <= 0 {
		return
	}
	dir := filepath.Join(c.dir, "blobs")
	type fileInfo struct {
		path string
		size int64
		mod  time.Time
	}
	var files []fileInfo
	var total int64
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		total += info.Size()
		files = append(files, fileInfo{path: path, size: info.Size(), mod: info.ModTime()})
		return nil
	})

	threshold := int64(float64(c.maxSize) * 0.9)
	if total <= threshold {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].mod.Before(files[j].mod)
	})
	for _, f := range files {
		if total <= threshold {
			break
		}
		if sz, err := os.Stat(f.path); err == nil {
			_ = os.Remove(f.path)
			total -= sz.Size()
		}
	}
}

// teeWriter 同时写 dst 与 file；file 写入失败则停止缓存但不影响 dst。
// count 记录成功写入 dst 的字节数（即透传客户端的总量）。
type teeWriter struct {
	dst   io.Writer
	file  io.Writer
	count int64
}

func (t *teeWriter) Write(p []byte) (int, error) {
	n, err := t.dst.Write(p)
	if err != nil {
		return n, err
	}
	t.count += int64(n)
	if t.file != nil {
		if _, ferr := t.file.Write(p[:n]); ferr != nil {
			t.file = nil
		}
	}
	return n, nil
}
