package api

import (
	"bytes"
	"encoding/json"
)

// PATCH 三态语义：缺键 = 不修改；显式 null = 清空；有值 = 设值。
//
// 用 *T 接收 JSON 时「缺键」与「显式 null」都会解成 nil，清空意图在入口被丢掉
// （IDE-7 的根因：界面清空发的就是 null）。patchString / patchInt 额外记录
// 「键是否出现」，把三态完整带到下游的规整函数与存储层。
//
// 约定：只有真正需要支持「显式 null = 清空」的字段才换成这两个类型，
// 其余字段保持 *T 的老语义（缺键/null 都表示不改），避免一次性放大行为变更面。

// patchString 是 PATCH 请求体里的字符串字段三态。
type patchString struct {
	// Set 表示请求体里出现了这个键（哪怕值是 null）。
	Set bool
	// Value 是键的值；Set && Value == nil 表示显式 null（清空）。
	Value *string
}

// UnmarshalJSON 实现三态解码：出现即 Set，null 保留为 nil，其余按字符串解码。
func (p *patchString) UnmarshalJSON(raw []byte) error {
	p.Set = true
	if isJSONNull(raw) {
		p.Value = nil
		return nil
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	p.Value = &v
	return nil
}

// patchInt 是 PATCH 请求体里的整数字段三态。
type patchInt struct {
	Set   bool
	Value *int
}

// UnmarshalJSON 实现三态解码：出现即 Set，null 保留为 nil，其余按整数解码。
func (p *patchInt) UnmarshalJSON(raw []byte) error {
	p.Set = true
	if isJSONNull(raw) {
		p.Value = nil
		return nil
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	p.Value = &v
	return nil
}

// isJSONNull 判断原始 JSON 值是否为 null（容忍前后空白）。
func isJSONNull(raw []byte) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
