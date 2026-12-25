// Package urlnorm canonicalizes links so that different spellings of the same page map to the
// same key.
//
// It applies only general rules: lowercasing the scheme and host, and removing the default
// port, fragment, trailing slash and tracking parameters.
// It has no site-specific cases (such as removing www or reordering parameters), which avoids
// mistaking different pages for the same one.
package urlnorm

import (
	"net/url"
	"strings"
)

// trackingExact lists the tracking parameters matched exactly by name (case-insensitive).
// These parameters identify the sharing or campaign channel, not the page itself; removing
// them does not affect locating the page.
var trackingExact = map[string]struct{}{
	// Click identifiers from ad and social platforms
	"fbclid": {}, "gclid": {}, "dclid": {}, "yclid": {}, "msclkid": {}, "twclid": {}, "igshid": {},
	// Email campaigns
	"mc_cid": {}, "mc_eid": {}, "_ga": {}, "_gl": {},
	// Sharing origin and scenario
	"from": {}, "ref": {}, "ref_src": {}, "scene": {}, "xtrack": {}, "mpshare": {}, "srcid": {},
	"sharer_sharetime": {}, "sharer_shareid": {}, "isappinstalled": {}, "clicktime": {}, "enterid": {},
	"share_token": {}, "nsukey": {},
}

// trackingPrefix lists the tracking parameter families matched by prefix.
var trackingPrefix = []string{"utm_", "spm", "sharer_"}

// Canonical returns the canonical form of a link.
//
// ref may be a relative URL, in which case it is resolved against base; when base is empty or
// invalid, ref must be absolute.
// Only http and https are readable pages: other schemes, empty strings and unparseable input
// all return an empty string, and the caller skips the link on that basis.
func Canonical(base, ref string) string {
	u := parse(base, strings.TrimSpace(ref))
	if u == nil {
		return ""
	}

	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Host = strings.TrimSuffix(u.Host, defaultPort(u.Scheme))
	u.Fragment, u.RawFragment = "", ""
	u.RawQuery = stripTracking(u.RawQuery)
	// The root-path slash is removed as well when there is no query string, so that https://a
	// and https://a/ map to the same key; it is kept when there is a query string, otherwise
	// the output would be https://a?q=1
	if strings.HasSuffix(u.Path, "/") && (u.Path != "/" || u.RawQuery == "") {
		u.Path = strings.TrimSuffix(u.Path, "/")
		// An empty RawPath means Path needs no escaping; otherwise the trailing slash is removed
		// from it in step with Path
		u.RawPath = strings.TrimSuffix(u.RawPath, "/")
	}
	return u.String()
}

// Host returns the host name of a link (lowercase, without the port); it returns an empty
// string when the link cannot be parsed.
func Host(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// parse resolves ref to an absolute URL.
func parse(base, ref string) *url.URL {
	ru, err := url.Parse(ref)
	if err != nil || ref == "" {
		return nil
	}
	if ru.IsAbs() {
		// An absolute URL does not depend on base any more: an invalid base has no effect
		return checkScheme(ru)
	}
	if base == "" {
		return nil
	}
	bu, err := url.Parse(strings.TrimSpace(base))
	if err != nil || bu.Host == "" {
		return nil
	}
	return checkScheme(bu.ResolveReference(ru))
}

// checkScheme 要求协议是 http 或 https;统一成小写,避免同一地址因大小写出现两个键。
func checkScheme(u *url.URL) *url.URL {
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil
	}
	return u
}

// defaultPort 返回协议的默认端口(带冒号),没有则返回空串。
func defaultPort(scheme string) string {
	switch scheme {
	case "http":
		return ":80"
	case "https":
		return ":443"
	}
	return ""
}

// stripTracking 从原始查询串里去掉跟踪参数。其余参数保持原有顺序与编码,
// 不经过解码再编码,避免改变服务端对参数的理解。
func stripTracking(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	kept := make([]string, 0, 8)
	removed := false
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		if isTracking(paramKey(pair)) {
			removed = true
			continue
		}
		kept = append(kept, pair)
	}
	if !removed {
		return rawQuery
	}
	return strings.Join(kept, "&")
}

// paramKey 返回 "key=value" 里的键(已解码,小写);没有等号时整段就是键。
func paramKey(pair string) string {
	key, _, _ := strings.Cut(pair, "=")
	if decoded, err := url.QueryUnescape(key); err == nil {
		key = decoded
	}
	return strings.ToLower(strings.TrimSpace(key))
}

// isTracking 判断参数名是否属于跟踪参数。
func isTracking(key string) bool {
	if _, ok := trackingExact[key]; ok {
		return true
	}
	for _, prefix := range trackingPrefix {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}
