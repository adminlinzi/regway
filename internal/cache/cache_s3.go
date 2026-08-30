package cache

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"regway/internal/config"
)

// s3Store 是基于 S3 兼容 API（AWS S3 / MinIO / 阿里云 OSS / 华为云 OBS）的对象存储缓存后端。
// 仅依赖标准库（net/http + crypto/hmac/sha256）实现 AWS SigV4 签名，无额外依赖。
//
// 注意：blob 以「流式单 PUT」上传，适用于绝大多数镜像层；超大层（需 multipart）不在本次范围。
// 实时读写依赖真实对象存储，单元测试仅覆盖确定性强的签名与键构造逻辑。
type s3Store struct {
	cfg    config.S3Config
	client *http.Client
}

// NewS3 创建对象存储后端。
func NewS3(cfg config.S3Config) *s3Store {
	return &s3Store{
		cfg:    cfg,
		client: &http.Client{Timeout: 30 * time.Minute},
	}
}

// Enabled 始终返回 true（s3 模式即启用缓存）。
func (s *s3Store) Enabled() bool { return true }

// ---- 对象键 ----

func (s *s3Store) blobKey(digest string) string {
	parts := strings.SplitN(digest, ":", 2)
	algo, hexv := "sha256", digest
	if len(parts) == 2 {
		algo, hexv = parts[0], parts[1]
	}
	return path.Join(s.cfg.Prefix, "blobs", algo, hexv)
}

func (s *s3Store) manifestKey(key string) string {
	return path.Join(s.cfg.Prefix, "manifests", safeName(key))
}

// ---- Store 接口实现 ----

// blobExists 通过 HEAD 判断 blob 是否已缓存。
func (s *s3Store) blobExists(digest string) bool {
	req, err := s.newRequest(http.MethodHead, s.blobKey(digest), nil, nil)
	if err != nil {
		return false
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// HasBlob 返回 (缓存路径, 是否命中)；对象存储无本地路径，命中时路径为空。
func (s *s3Store) HasBlob(digest string) (string, bool) {
	if s.blobExists(digest) {
		return "", true
	}
	return "", false
}

// ServeBlob 把已缓存的 blob 从对象存储流式返回给客户端（含 HEAD 支持）。
func (s *s3Store) ServeBlob(digest string, w http.ResponseWriter, r *http.Request) (bool, int64) {
	if !s.blobExists(digest) {
		return false, 0
	}
	req, err := s.newRequest(http.MethodGet, s.blobKey(digest), nil, nil)
	if err != nil {
		return false, 0
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, 0
	}
	size := resp.ContentLength
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Type", "application/octet-stream")
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return true, size
	}
	n, _ := io.Copy(w, resp.Body)
	return true, n
}

// PresignBlobURL 若 digest 对应的 blob 已缓存在对象存储，返回其预签名 GET URL
// （在 expiry 内可免鉴权直接访问）。客户端拿到后直接到对象存储拉取字节，网关不再
// 搬运数据。blob 不存在时返回 ("", false)。
func (s *s3Store) PresignBlobURL(digest string, expiry time.Duration) (string, bool) {
	if !s.blobExists(digest) {
		return "", false
	}
	u, err := s.objectURL(s.blobKey(digest))
	if err != nil {
		return "", false
	}
	return s.signPresignedURL(http.MethodGet, u, expiry), true
}

// signPresignedURL 以 AWS SigV4 查询参数方式对 urlStr 进行预签名，
// 生成可在 expiry 内免鉴权直接访问的 URL（用于把客户端 307 重定向到对象存储）。
func (s *s3Store) signPresignedURL(method, urlStr string, expiry time.Duration) string {
	u, err := url.Parse(urlStr)
	if err != nil {
		return urlStr
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	expires := int(expiry.Seconds())

	q := url.Values{}
	q.Set("X-Amz-Algorithm", algorithm)
	q.Set("X-Amz-Credential", fmt.Sprintf("%s/%s/%s/%s/aws4_request", s.cfg.AccessKeyID, dateStamp, s.cfg.Region, service))
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", strconv.Itoa(expires))
	q.Set("X-Amz-SignedHeaders", "host")

	canonicalURI := u.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	// 规范查询串：不含 X-Amz-Signature（它是对规范请求的签名结果，而非输入）。
	canonicalQuery := s3PresignQuery(q)
	u.RawQuery = canonicalQuery

	canonicalHeaders := "host:" + u.Host + "\n"
	signedHeaders := "host"
	payloadHash := unsignedPayload

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := strings.Join([]string{dateStamp, s.cfg.Region, service, "aws4_request"}, "/")
	stringToSign := strings.Join([]string{
		algorithm,
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signingKey := deriveSigningKey(s.cfg.SecretAccessKey, dateStamp, s.cfg.Region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	// 把计算出的签名追加进查询串，得到最终可公开访问的预签名 URL。
	q.Set("X-Amz-Signature", signature)
	u.RawQuery = s3PresignQuery(q)
	return u.String()
}

// s3PresignQuery 将查询参数按 SigV4 规范编码为排序后的查询串：
// 键按字典序排列，每个键/值按 RFC 3986 严格编码（空格编码为 %20，而非 +）。
func s3PresignQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		encodedKey := awsQueryEncode(k)
		for _, v := range q[k] {
			parts = append(parts, encodedKey+"="+awsQueryEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

func awsQueryEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// PutBlobStream 把 src 同时流式写给客户端 dst 与对象存储（best-effort：
// 对象存储写入失败不影响客户端收到完整数据）。
func (s *s3Store) PutBlobStream(digest string, src io.Reader, dst io.Writer) (int64, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- s.putObject(s.blobKey(digest), pr, "application/octet-stream")
	}()
	// 对象存储写入错误不阻断客户端：用 dropWriter 吞掉 pw 的写错误
	tw := io.TeeReader(src, &dropWriter{pw})
	n, copyErr := io.Copy(dst, tw)
	_ = pw.Close()
	if upErr := <-done; upErr != nil {
		log.Printf("[s3] blob 上传失败 digest=%s err=%v", digest, upErr)
	}
	return n, copyErr
}

// GetManifest 若命中且未过期则返回内容。
func (s *s3Store) GetManifest(key string) ([]byte, map[string]string, bool) {
	req, err := s.newRequest(http.MethodGet, s.manifestKey(key), nil, nil)
	if err != nil {
		return nil, nil, false
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, false
	}
	// 校验过期时间（存于 x-amz-meta-expiry）
	if exp := resp.Header.Get("X-Amz-Meta-Expiry"); exp != "" {
		if ts, err := strconv.ParseInt(exp, 10, 64); err == nil && time.Now().Unix() > ts {
			return nil, nil, false
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, nil, false
	}
	headers := map[string]string{}
	for _, k := range []string{"Content-Type", "Docker-Content-Digest", "Etag"} {
		if v := resp.Header.Get(k); v != "" {
			headers[k] = v
		}
	}
	return body, headers, true
}

// PutManifest 写入 manifest 内容，并把响应头与过期时间存为对象元数据。
func (s *s3Store) PutManifest(key string, body []byte, headers map[string]string, ttlMin int) {
	meta := map[string]string{}
	for k, v := range headers {
		meta["X-Amz-Meta-"+k] = v
	}
	meta["X-Amz-Meta-Expiry"] = strconv.FormatInt(time.Now().Add(time.Duration(ttlMin)*time.Minute).Unix(), 10)
	req, err := s.newRequest(http.MethodPut, s.manifestKey(key), bytes.NewReader(body), meta)
	if err != nil {
		log.Printf("[s3] manifest 上传失败 key=%s err=%v", key, err)
		return
	}
	resp, err := s.client.Do(req)
	if err != nil {
		log.Printf("[s3] manifest 上传失败 key=%s err=%v", key, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Printf("[s3] manifest 上传返回 %d key=%s", resp.StatusCode, key)
	}
}

// ---- 底层 S3 请求与 SigV4 签名 ----

// newRequest 构造一个已签名的 S3 请求。meta 中的键会被加上 x-amz-meta- 前缀（已在调用处处理）。
func (s *s3Store) newRequest(method, key string, body io.Reader, meta map[string]string) (*http.Request, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, err
	}
	req.Host = req.URL.Host
	payloadHash := unsignedPayload
	if method == http.MethodPut && body != nil {
		// 小 body（manifest）计算真实哈希；大 blob 走 UNSIGNED-PAYLOAD
		if b, ok := body.(*bytes.Reader); ok {
			buf, _ := io.ReadAll(b)
			payloadHash = sha256Hex(buf)
			req.Body = io.NopCloser(bytes.NewReader(buf))
		}
	}
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("X-Amz-Date", amzDate())
	for k, v := range meta {
		req.Header.Set(k, v)
	}
	signV4(req, s.cfg.Region, s.cfg.AccessKeyID, s.cfg.SecretAccessKey)
	return req, nil
}

// putObject 以流式 PUT 上传（UNSIGNED-PAYLOAD）。
func (s *s3Store) putObject(key string, body io.Reader, contentType string) error {
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPut, u, body)
	if err != nil {
		return err
	}
	req.Host = req.URL.Host
	req.Header.Set("X-Amz-Content-Sha256", unsignedPayload)
	req.Header.Set("X-Amz-Date", amzDate())
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	signV4(req, s.cfg.Region, s.cfg.AccessKeyID, s.cfg.SecretAccessKey)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("s3 put %s 返回 %d", key, resp.StatusCode)
	}
	return nil
}

// objectURL 构造对象访问 URL（支持 path-style 与 virtual-hosted-style）。
func (s *s3Store) objectURL(key string) (string, error) {
	base := s.cfg.Endpoint
	if base == "" {
		return "", fmt.Errorf("s3 endpoint 未配置")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	key = strings.TrimPrefix(key, "/")
	if s.cfg.UsePathStyle {
		// http://minio:9000/bucket/prefix/key
		u.Path = path.Join(u.Path, s.cfg.Bucket, key)
	} else {
		// https://bucket.s3.amazonaws.com/prefix/key
		host := s.cfg.Bucket + "." + strings.TrimSuffix(u.Host, "/")
		u.Host = host
		u.Path = path.Join(u.Path, key)
	}
	return u.String(), nil
}

// ---- AWS SigV4 签名（标准库实现） ----

const (
	algorithm       = "AWS4-HMAC-SHA256"
	service         = "s3"
	unsignedPayload = "UNSIGNED-PAYLOAD"
)

func amzDate() string {
	return time.Now().UTC().Format("20060102T150405Z")
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// deriveSigningKey 计算 SigV4 签名密钥（AWS4+secret → date → region → service → aws4_request）。
func deriveSigningKey(secret, dateStamp, region, svc string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, svc)
	return hmacSHA256(kService, "aws4_request")
}

// signV4 为请求计算并写入 Authorization 头。
func signV4(req *http.Request, region, accessKey, secret string) {
	now := req.Header.Get("X-Amz-Date")
	if now == "" {
		now = amzDate()
		req.Header.Set("X-Amz-Date", now)
	}
	dateStamp := now[:8]
	payloadHash := req.Header.Get("X-Amz-Content-Sha256")
	if payloadHash == "" {
		payloadHash = sha256Hex(nil)
		req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	}

	// 规范头：host 必含；其余按字典序
	host := req.URL.Host
	req.Header.Set("Host", host)
	var headers []string
	headers = append(headers, "host:"+host)
	signedHeaders := "host"
	// x-amz-* 头也需签名
	for _, k := range []string{"X-Amz-Content-Sha256", "X-Amz-Date"} {
		if v := req.Header.Get(k); v != "" {
			headers = append(headers, strings.ToLower(k)+":"+v)
			signedHeaders += ";" + strings.ToLower(k)
		}
	}
	sortHeaders(headers)

	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalQuery := req.URL.RawQuery // S3 对象 URL 通常无查询参数

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		strings.Join(headers, "\n") + "\n",
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := strings.Join([]string{dateStamp, region, service, "aws4_request"}, "/")
	stringToSign := strings.Join([]string{
		algorithm,
		now,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signingKey := deriveSigningKey(secret, dateStamp, region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		algorithm, accessKey, scope, signedHeaders, signature,
	))
}

// dropWriter 吞掉所有写错误（用于 best-effort 的副写入目标，如对象存储）。
type dropWriter struct{ w io.Writer }

func (d *dropWriter) Write(p []byte) (int, error) {
	n, err := d.w.Write(p)
	if err != nil {
		return len(p), nil // 吞掉错误，保证主目标（客户端）不受影响
	}
	return n, nil
}

// sortHeaders 对规范头按字典序排序（AWS SigV4 要求）。
func sortHeaders(h []string) {
	for i := 1; i < len(h); i++ {
		for j := i; j > 0 && h[j] < h[j-1]; j-- {
			h[j], h[j-1] = h[j-1], h[j]
		}
	}
}
