package store

import "unicode/utf8"

// TruncateUTF8 按字节上限截断字符串，并回退到合法的 UTF-8 字符起始边界，避免切碎多字节字符。
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}
