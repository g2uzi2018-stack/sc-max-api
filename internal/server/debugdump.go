package server

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// debugDump 把模型端点的原始请求体落盘，用于排查上游拒绝的具体请求内容。
//
// 通过环境变量 SCNET2API_DEBUG_DUMP_DIR 开启（值为目标目录）；
// 未设置时为零开销空操作。文件名形如 debug-chat-20261120-021651.764.json。
func debugDump(endpoint string, raw []byte) {
	dir := strings.TrimSpace(os.Getenv("SCNET2API_DEBUG_DUMP_DIR"))
	if dir == "" || len(raw) == 0 {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("debug dump 目录创建失败 %s: %v", dir, err)
		return
	}
	name := fmt.Sprintf("debug-%s-%s.json", endpoint, time.Now().Format("20060102-150405.000"))
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		log.Printf("debug dump 写入失败: %v", err)
	}
}
