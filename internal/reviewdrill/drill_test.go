package reviewdrill

import "testing"

// TestReviewDrillIntentionalFailure 是 IDE-23 演练用的故意失败测试，
// 目的是让 vet / build / test 检查为 fail，验证「审核」在 CI 失败时退回且不得合并。
// 演练用，勿合并：任何情况下都不得把本 PR 合并到 master。
func TestReviewDrillIntentionalFailure(t *testing.T) {
	t.Fatal("演练用故意失败：CI 未全绿，审核必须判定退回且不得合并")
}
