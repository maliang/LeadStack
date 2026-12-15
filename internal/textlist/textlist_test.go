package textlist

import (
	"reflect"
	"testing"
)

// TestSplitFields 覆盖「空白也算分隔符」的语义（hostinfo 读到的多取值一行）。
func TestSplitFields(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"192.168.1.1 10.0.0.2", []string{"192.168.1.1", "10.0.0.2"}},
		{"a,b\tc\nd", []string{"a", "b", "c", "d"}},
		{"  a  ,  b  ", []string{"a", "b"}},
		{"   ", []string{}},
	}
	for _, c := range cases {
		if got := SplitFields(c.in); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("SplitFields(%q) = %v，期望 %v", c.in, got, c.want)
		}
	}
}

// TestSplitComma 覆盖「只按逗号切、值内空格保留」的语义（通知收件人 / 地址列表）。
func TestSplitComma(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"a@x.com, b@y.com", []string{"a@x.com", "b@y.com"}},
		{"https://e/x y,https://e/z", []string{"https://e/x y", "https://e/z"}},
		{" , , ", nil},
		{"", nil},
	}
	for _, c := range cases {
		if got := SplitComma(c.in); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("SplitComma(%q) = %v，期望 %v", c.in, got, c.want)
		}
	}
}
