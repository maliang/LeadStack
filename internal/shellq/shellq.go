// Package shellq 提供「把任意值安全放进 POSIX shell 命令」的引号工具。
//
// 之前 deploy、remote、api 三个包各自抄了一份实现（内容完全一致）。这类转义一旦
// 某处漏改就是命令注入，所以统一成单一事实来源：需要拼命令的包都用这里的 Quote。
package shellq

import "strings"

// Quote 把值包成 POSIX 单引号字面量（内部单引号用 '\” 转义），杜绝命令注入。
//
// 单引号内除了单引号本身没有任何可解释字符，所以 $、反引号、反斜杠、
// 双引号、换行都会被原样保留，不会展开或分割命令。
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
