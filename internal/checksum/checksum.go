// Package checksum 归一化哈希校验值。
//
// sha256 的「去空白 + 转小写 + 64 位十六进制」规则原先在 api（url 制品）与 agent
// （自升级包）各写了一份，报错文案还不一样。校验规则属于契约，统一到这里，
// 免得某一边放宽或收紧后另一边没跟上。
package checksum

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// NormalizeSHA256 归一化一个 sha256 校验值：去首尾空白、转小写，必须是 64 位十六进制。
func NormalizeSHA256(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", errors.New("缺少 sha256 校验值（可用 shasum -a 256 <文件> 计算）")
	}
	if len(v) != 64 {
		return "", fmt.Errorf("sha256 必须是 64 位十六进制字符串，实际长度 %d", len(v))
	}
	if _, err := hex.DecodeString(v); err != nil {
		return "", errors.New("sha256 只能包含十六进制字符 0-9a-f")
	}
	return v, nil
}
