package shellq

import "testing"

// TestQuote 覆盖命令注入的典型载荷：转义后必须落在单引号字面量里，
// 内容原样保留（shell 不会再解释 $、反引号、分号等）。
func TestQuote(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plain", "'plain'"},
		{"", "''"},
		{"a b", "'a b'"},
		{"it's", `'it'\''s'`},
		{"$(rm -rf /)", `'$(rm -rf /)'`},
		{"`id`", "'`id`'"},
		{"a;b&&c|d", "'a;b&&c|d'"},
		{"line1\nline2", "'line1\nline2'"},
		{"'", `''\'''`},
	}
	for _, c := range cases {
		if got := Quote(c.in); got != c.want {
			t.Fatalf("Quote(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}
