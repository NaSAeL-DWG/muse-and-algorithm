package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"

	"ai-gallery/backend/internal/application"
)

// main 仅在首次初始化时输出管理员密码，秘密文件独立于SQLite存储。
func main() {
	path := flag.String("secrets", "data/secrets.json", "服务端秘密文件路径")
	password := flag.String("password", "", "管理员初始密码；省略时随机生成")
	flag.Parse()
	if *password == "" {
		*password = os.Getenv("GALLERY_ADMIN_PASSWORD")
	}
	generated := *password == ""
	value, err := application.Bootstrap(*path, *password)
	if err != nil {
		slog.Error("初始化失败", "error", err)
		os.Exit(1)
	}
	if generated {
		fmt.Println("服务端秘密文件已初始化。请妥善保存管理员密码：")
		fmt.Println(value)
	} else {
		fmt.Println("服务端秘密文件已初始化，管理员密码采用提供的配置。")
	}
}
