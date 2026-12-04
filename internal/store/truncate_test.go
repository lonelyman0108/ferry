package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		maxBytes int
		want     string
	}{
		{name: "空字符串", in: "", maxBytes: 10, want: ""},
		{name: "零上限", in: "你好世界", maxBytes: 0, want: ""},
		{name: "负上限", in: "你好世界", maxBytes: -3, want: ""},
		{name: "未超限", in: "你好世界", maxBytes: 12, want: "你好世界"},
		{name: "中文首字不足一字", in: "你好世界", maxBytes: 2, want: ""},
		{name: "中文恰好一字", in: "你好世界", maxBytes: 3, want: "你"},
		{name: "中文切在第二字首字节后", in: "你好世界", maxBytes: 4, want: "你"},
		{name: "中文切在第二字尾字节前", in: "你好世界", maxBytes: 5, want: "你"},
		{name: "中文恰好两字", in: "你好世界", maxBytes: 6, want: "你好"},
		{name: "中英混合切在中文中间", in: "err:无效参数", maxBytes: 6, want: "err:"},
		{name: "中英混合恰好包含中文", in: "err:无效参数", maxBytes: 7, want: "err:无"},
		{name: "四字节字符不足", in: "🎉中文", maxBytes: 3, want: ""},
		{name: "四字节字符恰好", in: "🎉中文", maxBytes: 4, want: "🎉"},
		{name: "四字节后中文不足", in: "🎉中文", maxBytes: 6, want: "🎉"},
		{name: "四字节后中文恰好", in: "🎉中文", maxBytes: 7, want: "🎉中"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncateUTF8(tc.in, tc.maxBytes)
			if got != tc.want {
				t.Errorf("TruncateUTF8(%q, %d) = %q，期望 %q", tc.in, tc.maxBytes, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("TruncateUTF8(%q, %d) 结果不是合法 UTF-8：%x", tc.in, tc.maxBytes, []byte(got))
			}
			if tc.maxBytes > 0 && len(got) > tc.maxBytes {
				t.Errorf("TruncateUTF8(%q, %d) 长度 %d 超过上限", tc.in, tc.maxBytes, len(got))
			}
		})
	}

	// 验证数据库常用列宽（255 / 512 字节）对长中文错误信息的边界安全。
	longErr := "拉取仓库索引失败：" + strings.Repeat("连接被远端主机重置，请检查网络配置。", 30)
	for _, limit := range []int{255, 512} {
		got := TruncateUTF8(longErr, limit)
		if len(got) > limit || len(got) < limit-3 {
			t.Errorf("limit=%d 截断后字节数 = %d，不在预期区间", limit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Errorf("limit=%d 截断后出现非法 UTF-8 字节", limit)
		}
	}
}
