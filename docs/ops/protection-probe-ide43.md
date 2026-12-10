# 分支保护负向验证（IDE-43 · 演练用）

本文件仅用于验证 `master` 分支保护是否拒绝「CI 未通过」的合并请求。
不涉及任何业务代码；验证结束后分支与 PR 会被删除。

- 触发单：IDE-43
- 验证项：required status checks（vet / build / test、docker build、goreleaser 快照构建）
