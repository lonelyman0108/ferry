// Package rules 定义来源的匹配规则和取值方式，并在服务端按同样的规则复核手机回传的请求。
//
// 手机端脚本 ferry.js 用同一套语义取值，两边共用 testdata/extract_cases.json 里的样例做测试。
package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 取值位置。
const (
	InHeader   = "header"
	InCookie   = "cookie"
	InQuery    = "query"
	InBodyJSON = "body_json"
	InBodyForm = "body_form"
	InRegex    = "regex"
)

// regex 取值的作用对象。
const (
	RegexOnURL  = "url"
	RegexOnBody = "body"
)

// Request 是一次待匹配、待取值的 HTTP 请求。
type Request struct {
	Method  string
	URL     string
	Headers http.Header
	Body    []byte
}

// Matcher 是一条请求匹配规则。
type Matcher struct {
	// Host 是精确域名，或 "*.example.com" 形式的通配（匹配任意一级及多级子域，不含 example.com 本身）。
	Host string
	// PathRegex 匹配 URL 的 path 部分，不含 query；为空表示任意路径。
	PathRegex string
	// Method 为空表示任意方法。
	Method string
}

// Field 描述从请求里取一个值的方式。
type Field struct {
	In string
	// Path 的含义随 In 而定：请求头名、Cookie 名、query 参数名、JSON 点路径、表单键名，或正则表达式。
	Path string
	// RegexOn 只在 In 为 regex 时使用，取 url 或 body。
	RegexOn string
}

// PartError 指出规则里出错的是哪一项。Part 是该项在来源定义里的键名（如 host、path、in、regex_on），
// 调用方据此给出精确的出错位置；错误文字与 Err 相同。
type PartError struct {
	Part string
	Err  error
}

func (e *PartError) Error() string { return e.Err.Error() }
func (e *PartError) Unwrap() error { return e.Err }

// Invalid 返回指向 part 这一项的错误，format 和 args 同 fmt.Errorf。
func Invalid(part, format string, args ...any) error {
	return &PartError{Part: part, Err: fmt.Errorf(format, args...)}
}

// ValidateJSRegex 检查正则是否兼容移动端 ES2015 的 new RegExp，拒绝 Go RE2 独有的语法。
func ValidateJSRegex(pattern string) error {
	if _, err := regexp.Compile(pattern); err != nil {
		return fmt.Errorf("正则表达式语法错误：%w", err)
	}
	inClass := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c == '\\' {
			if i+1 >= len(pattern) {
				break
			}
			next := pattern[i+1]
			switch next {
			case 'p', 'P':
				return fmt.Errorf("不支持 Unicode 属性类 \\%c{...}，移动端 ES2015 正则引擎不兼容", next)
			case 'Q', 'E':
				return fmt.Errorf("不支持 Go 独有字面量转义 \\%c，移动端 ES2015 正则引擎不兼容", next)
			case 'x':
				if i+2 < len(pattern) && pattern[i+2] == '{' {
					return errors.New("不支持带花括号的十六进制转义 \\x{...}，请改用 \\xHH 或 \\uHHHH")
				}
			case 'A', 'z':
				if !inClass {
					return fmt.Errorf("不支持 Go 独有锚点 \\%c，请改用 ^ 或 $", next)
				}
			}
			i++
			continue
		}
		if inClass {
			if cls, ok := posixClassAt(pattern, i); ok {
				return fmt.Errorf("不支持 POSIX 字符类 %s，移动端 ES2015 正则引擎不兼容", cls)
			}
			if c == ']' {
				inClass = false
			}
			continue
		}
		if c == '[' {
			inClass = true
			// 字符类开头紧跟的 ] 或 ^] 属于字面字符，不是闭合符。
			if i+1 < len(pattern) && pattern[i+1] == '^' {
				i++
			}
			if i+1 < len(pattern) && pattern[i+1] == ']' {
				i++
			}
			continue
		}
		if c == '(' && i+1 < len(pattern) && pattern[i+1] == '?' {
			if i+2 >= len(pattern) {
				return errors.New("不支持不完整的分组语法 (?")
			}
			switch pattern[i+2] {
			case ':':
				// (?:...) 非捕获分组在 Go RE2 与 ES2015 中均受支持。
			case 'P':
				return errors.New("不支持命名捕获组 (?P<...>)，移动端 ES2015 正则引擎不兼容")
			default:
				end := i + 2
				for end < len(pattern) && pattern[end] != ')' && pattern[end] != ':' {
					end++
				}
				token := pattern[i:min(end+1, len(pattern))]
				return fmt.Errorf("不支持正则内联标志 %s，移动端 ES2015 正则引擎不兼容", token)
			}
		}
	}
	return nil
}

func posixClassAt(s string, i int) (string, bool) {
	if i+4 >= len(s) || s[i] != '[' || s[i+1] != ':' {
		return "", false
	}
	j := i + 2
	if s[j] == '^' {
		j++
	}
	start := j
	for j < len(s) && 'a' <= s[j] && s[j] <= 'z' {
		j++
	}
	if j > start && j+1 < len(s) && s[j] == ':' && s[j+1] == ']' {
		return s[i : j+2], true
	}
	return "", false
}

func compileRuleRegex(pattern string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	if err := ValidateJSRegex(pattern); err != nil {
		return nil, err
	}
	return re, nil
}

// Validate 检查匹配规则本身是否合法。返回的错误是 *PartError，指向 host 或 path。
func (m Matcher) Validate() error {
	h := strings.TrimPrefix(m.Host, "*.")
	if h == "" || strings.ContainsAny(h, "*/: ") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return Invalid("host", "域名 %q 不合法，仅支持精确域名或 *.example.com 形式", m.Host)
	}
	if m.PathRegex != "" {
		if _, err := regexp.Compile(m.PathRegex); err != nil {
			return Invalid("path", "路径正则不合法：%w", err)
		}
		if err := ValidateJSRegex(m.PathRegex); err != nil {
			return Invalid("path", "路径正则不兼容移动端 JavaScript：%w", err)
		}
		// 订阅里 Surge 用逗号、Loon 用空格分隔参数，正则里出现它们会让订阅解析出错。
		if strings.ContainsAny(m.PathRegex, ", \t") {
			return Invalid("path", `路径正则不能包含逗号或空白字符（订阅格式的分隔符）；逗号请写作 \x2C，空格请写作 \x20`)
		}
	}
	return nil
}

// Validate 检查取值规则本身是否合法。返回的错误是 *PartError，指向 in、path 或 regex_on。
func (f Field) Validate() error {
	switch f.In {
	case InHeader, InCookie, InQuery, InBodyJSON, InBodyForm:
		if strings.TrimSpace(f.Path) == "" {
			return Invalid("path", "读取位置 %s 缺少 path", f.In)
		}
	case InRegex:
		re, err := regexp.Compile(f.Path)
		if err != nil {
			return Invalid("path", "读取正则不合法：%w", err)
		}
		if err := ValidateJSRegex(f.Path); err != nil {
			return Invalid("path", "读取正则不兼容移动端 JavaScript：%w", err)
		}
		if re.NumSubexp() < 1 {
			return Invalid("path", "读取正则至少需要一个捕获组")
		}
		if f.RegexOn != RegexOnURL && f.RegexOn != RegexOnBody {
			return Invalid("regex_on", "regex 读取须指定 regex_on 为 url 或 body")
		}
	default:
		return Invalid("in", "不支持的读取位置 %q", f.In)
	}
	return nil
}

// NeedsBody 表示取这个值需要请求正文。
func (f Field) NeedsBody() bool {
	return f.In == InBodyJSON || f.In == InBodyForm || (f.In == InRegex && f.RegexOn == RegexOnBody)
}

// Match 判断请求是否命中规则。规则不合法时视为不命中。
func (m Matcher) Match(r Request) bool {
	u, err := url.Parse(r.URL)
	if err != nil {
		return false
	}
	if m.Method != "" && !strings.EqualFold(m.Method, r.Method) {
		return false
	}
	if !HostMatches(m.Host, u.Hostname()) {
		return false
	}
	if m.PathRegex == "" {
		return true
	}
	re, err := compileRuleRegex(m.PathRegex)
	if err != nil {
		return false
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return re.MatchString(path)
}

// HostMatches 判断 host 是否符合 pattern（精确或 *. 通配），不区分大小写。
func HostMatches(pattern, host string) bool {
	pattern, host = strings.ToLower(pattern), strings.ToLower(strings.TrimSuffix(host, "."))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if suffix, ok := strings.CutPrefix(pattern, "*."); ok {
		return strings.HasSuffix(host, "."+suffix)
	}
	return host == pattern
}

// Extract 从请求里取值。没取到时 ok 为 false；规则本身不合法时返回 error。
func (f Field) Extract(r Request) (value string, ok bool, err error) {
	switch f.In {
	case InHeader:
		vs := r.Headers.Values(f.Path)
		if len(vs) == 0 {
			return "", false, nil
		}
		return vs[0], true, nil
	case InCookie:
		for _, line := range r.Headers.Values("Cookie") {
			cookies, err := http.ParseCookie(line)
			if err == nil {
				for _, c := range cookies {
					if c.Name == f.Path {
						return c.Value, true, nil
					}
				}
				continue
			}
			if v, ok := extractCookieTolerant(line, f.Path); ok {
				return v, true, nil
			}
		}
		return "", false, nil
	case InQuery:
		u, err := url.Parse(r.URL)
		if err != nil {
			return "", false, nil
		}
		q := parseQueryTolerant(u.RawQuery)
		v, ok := q[f.Path]
		return v, ok, nil
	case InBodyJSON:
		return jsonPath(r.Body, f.Path)
	case InBodyForm:
		q := parseQueryTolerant(string(r.Body))
		v, ok := q[f.Path]
		return v, ok, nil
	case InRegex:
		re, err := compileRuleRegex(f.Path)
		if err != nil {
			return "", false, err
		}
		subject := r.URL
		if f.RegexOn == RegexOnBody {
			subject = string(r.Body)
		}
		m := re.FindStringSubmatch(subject)
		if len(m) < 2 {
			return "", false, nil
		}
		return m[1], true, nil
	}
	return "", false, fmt.Errorf("不支持的读取位置 %q", f.In)
}

// parseQueryTolerant 逐项解析 a=1&b=2 形式的查询串或表单正文，与 ferry.js 的 parseQuery 保持一致：
// 仅按 & 拆段，允许值中包含未编码分号；单项百分号解码失败或产生非法 UTF-8 时跳过该项，不影响其他键。
func parseQueryTolerant(raw string) map[string]string {
	out := make(map[string]string)
	if raw == "" {
		return out
	}
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		rawKey, rawVal, hasEq := strings.Cut(part, "=")
		k, err := url.QueryUnescape(rawKey)
		if err != nil || !utf8.ValidString(k) {
			continue
		}
		v := ""
		if hasEq {
			v, err = url.QueryUnescape(rawVal)
			if err != nil || !utf8.ValidString(v) {
				continue
			}
		}
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return out
}

// extractCookieTolerant 在 http.ParseCookie 因同行其他非法项失败时回退，按分号拆分匹配，与 ferry.js 语义一致。
func extractCookieTolerant(line, name string) (string, bool) {
	for _, part := range strings.Split(line, ";") {
		p := strings.TrimSpace(part)
		eq := strings.IndexByte(p, '=')
		if eq > 0 && p[:eq] == name {
			v := p[eq+1:]
			if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
				v = v[1 : len(v)-1]
			}
			return v, true
		}
	}
	return "", false
}

// jsonPath 按点路径取 JSON 里的值，数组用数字下标（如 data.list.0.id）。
// 字符串原样返回；数字、布尔原样输出 JSON 文本；对象和数组输出紧凑 JSON；null 视为没取到。
func jsonPath(body []byte, path string) (string, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var cur any
	if err := dec.Decode(&cur); err != nil {
		return "", false, nil
	}
	for _, seg := range strings.Split(path, ".") {
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[seg]
			if !ok {
				return "", false, nil
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(v) {
				return "", false, nil
			}
			cur = v[i]
		default:
			return "", false, nil
		}
	}
	switch v := cur.(type) {
	case nil:
		return "", false, nil
	case string:
		return v, true, nil
	case json.Number:
		return v.String(), true, nil
	case bool:
		return strconv.FormatBool(v), true, nil
	default:
		// 不做 HTML 转义：ferry.js 的 JSON.stringify 不转义 <、>、&，两边输出要一致。
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return "", false, err
		}
		return strings.TrimSuffix(buf.String(), "\n"), true, nil
	}
}
