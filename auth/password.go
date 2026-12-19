// Package auth 提供认证与授权：argon2id 口令散列、cookie 会话、权限中间件。
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id 参数（OWASP 推荐档位的折中，见 docs/DESIGN.md）。
const (
	argonTime    = 1
	argonMemory  = 64 * 1024
	argonThreads = 4
	argonKeyLen  = 32
	saltLen      = 16
)

// randReader 是随机数来源；默认 crypto/rand.Reader，测试可替换（只影响本包，
// 不动全局 crypto/rand.Reader，避免干扰 pgx/SCRAM 等其它并发使用方）。
var randReader io.Reader = rand.Reader

// HashPassword 用 argon2id 计算口令散列，返回编码串（含参数与 salt）。
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	// 用 io.ReadFull(rand.Reader) 而不是 crypto/rand.Read：后者在 Go 1.24+ 里读取
	// 失败会直接 fatal，错误分支不可达也不可测；io.ReadFull 保留可传播的错误。
	if _, err := io.ReadFull(randReader, salt); err != nil {
		return "", fmt.Errorf("auth: 生成 salt 失败: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("argon2id$%d$%d$%d$%s$%s",
		argonTime, argonMemory, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// 散列参数的安全边界：这些值来自待校验的编码串（可能不可信），
// 不设限会让 t=0/p=0 在 argon2.IDKey 里 panic，或 m 过大直接 OOM，
// 也会让空散列（want 长度为 0）被 ConstantTimeCompare([],[])==1 误判为「通过」。
const (
	minHashLen  = 16         // 散列字节数下限（argon2 输出至少 16 字节）
	minSaltLen  = 8          // salt 字节数下限
	maxArgonMem = 256 * 1024 // 内存上限 256 MiB
)

// VerifyPassword 校验口令与编码串是否匹配（常量时间比较）。
// 格式不合法、参数越界或散列为空时返回 (false, error)，绝不视为通过。
func VerifyPassword(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "argon2id" {
		return false, fmt.Errorf("auth: 无法识别的口令散列格式")
	}
	var t, m uint32
	var p uint8
	if _, err := fmt.Sscanf(strings.Join(parts[1:4], " "), "%d %d %d", &t, &m, &p); err != nil {
		return false, fmt.Errorf("auth: 口令散列参数解析失败: %w", err)
	}
	if t < 1 || p < 1 || m < 8 || m > maxArgonMem {
		return false, fmt.Errorf("auth: 口令散列参数越界（t=%d m=%d p=%d）", t, m, p)
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < minSaltLen {
		return false, fmt.Errorf("auth: salt 解码失败或过短")
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) < minHashLen {
		return false, fmt.Errorf("auth: 散列解码失败或过短")
	}
	if len(want) > 255 {
		return false, fmt.Errorf("auth: 散列长度越界")
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
