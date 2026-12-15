package checksum

import (
	"strings"
	"testing"
)

func TestNormalizeSHA256(t *testing.T) {
	hex64 := strings.Repeat("ab", 32)

	got, err := NormalizeSHA256("  " + strings.ToUpper(hex64) + "\n")
	if err != nil {
		t.Fatalf("大小写/空白应被归一化: %v", err)
	}
	if got != hex64 {
		t.Fatalf("归一化结果 = %q，期望 %q", got, hex64)
	}

	bad := []struct{ name, in string }{
		{"空值", "   "},
		{"长度不足", strings.Repeat("a", 63)},
		{"长度超出", strings.Repeat("a", 65)},
		{"非十六进制", strings.Repeat("z", 64)},
	}
	for _, c := range bad {
		if _, err := NormalizeSHA256(c.in); err == nil {
			t.Fatalf("%s 应被拒绝", c.name)
		}
	}
}
