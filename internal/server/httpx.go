package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/lonelyman0108/ferry/internal/source"
)

const maxBodyBytes = 1 << 20

type errorBody struct {
	Error   string   `json:"error"`
	Details []string `json:"details,omitempty"`
	// Problems 与 Details 一一对应，另带出错位置，界面据此把错误显示在对应的输入框下方。
	Problems []source.Problem `json:"problems,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

// isJSON 判断请求是否声明了 JSON 正文。跨站表单发不出这种请求，
// 所以要求写操作带上它，可以挡住借用 Cookie 的跨站请求。
func isJSON(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// decodeJSON 读取 JSON 正文，拒绝未知字段和超过 1 MB 的正文。失败时已写好响应，返回 false。
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !isJSON(r) {
		writeError(w, http.StatusUnsupportedMediaType, "请求正文须为 application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "请求正文过大")
		} else {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("请求正文不是合法的 JSON：%v", err))
		}
		return false
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "请求正文仅允许包含一个 JSON 对象")
		return false
	}
	return true
}

// parseTrustedProxies 解析受信任反向代理的 IP 与 CIDR 网段列表，忽略无效条目。
func parseTrustedProxies(raw []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			if p.Addr().Is4In6() {
				bits := p.Bits() - 96
				if bits < 0 {
					bits = 0
				}
				p = netip.PrefixFrom(p.Addr().Unmap(), bits)
			}
			out = append(out, p.Masked())
			continue
		}
		if a, err := netip.ParseAddr(s); err == nil {
			a = a.Unmap()
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

func matchesProxyPrefixes(prefixes []netip.Prefix, addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// directIP 返回 TCP 连接的对端 IP，不读取任何转发头。
func directIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) trustedProxyList() []netip.Prefix {
	s.mu.RLock()
	proxies := s.trustedProxies
	s.mu.RUnlock()
	return proxies
}

func (s *Server) isTrustedProxy(remoteAddr string) bool {
	proxies := s.trustedProxyList()
	if len(proxies) == 0 {
		return false
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	return matchesProxyPrefixes(proxies, addr)
}

// clientIP 返回请求来源 IP；仅当直连对端命中 trusted_proxies 时，才从右向左解析 X-Forwarded-For。
func (s *Server) clientIP(r *http.Request) string {
	direct := directIP(r)
	proxies := s.trustedProxyList()
	if len(proxies) == 0 {
		return direct
	}
	peerAddr, err := netip.ParseAddr(strings.TrimSpace(direct))
	if err != nil || !matchesProxyPrefixes(proxies, peerAddr) {
		return direct
	}
	var addrs []netip.Addr
	for _, hdr := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(hdr, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if a, err := netip.ParseAddr(part); err == nil {
				addrs = append(addrs, a.Unmap())
			}
		}
	}
	if len(addrs) == 0 {
		return direct
	}
	for i := len(addrs) - 1; i >= 0; i-- {
		if !matchesProxyPrefixes(proxies, addrs[i]) {
			return addrs[i].String()
		}
	}
	return addrs[0].String()
}

// isHTTPS 判断请求是否经由 HTTPS 到达；仅当直连对端命中 trusted_proxies 时采信 X-Forwarded-Proto。
func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !s.isTrustedProxy(r.RemoteAddr) {
		return false
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}
