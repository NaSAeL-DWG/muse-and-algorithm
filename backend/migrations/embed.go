package migrations

import "embed"

// Files 将版本化 SQL 随迁移命令打包，保持部署产物与结构版本一致。
//
//go:embed *.sql
var Files embed.FS

const Version int64 = 6
