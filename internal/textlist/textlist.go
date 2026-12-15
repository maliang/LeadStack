// Package textlist 提供「把用户填的一串值切成列表」的统一实现。
//
// 之前 hostinfo（按空白 + 逗号切）与 notify（只按逗号切）各写了一份 splitList，
// 名字一样、语义不同，读代码时很容易以为可以互换。这里把两种语义分开命名，
// 调用方按需选一个，实现只留一份。
package textlist

import "strings"

// SplitFields 按逗号与任意空白（空格 / 制表符 / 换行）切分，丢弃空项。
//
// 用于「一条记录里可能是空格分隔的多取值」的场景，例如 hostinfo 从 dmidecode /
// 系统文件里读到的多个地址。
func SplitFields(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// SplitComma 只按逗号切分，保留值内部的空格（仅去首尾空白），丢弃空项。
//
// 用于「用户显式用逗号分隔」的配置项，例如通知渠道的收件人 / 地址列表：
// 单个值里带空格是合法的，按空白切会把一个值拆成两个错的。
func SplitComma(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
