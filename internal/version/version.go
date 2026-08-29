// Package version 保存由编译期 -ldflags 注入的版本信息。
package version

// 以下变量在 CI 中通过 -ldflags "-X .../internal/version.Version=vX.Y.Z" 覆盖。
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)
