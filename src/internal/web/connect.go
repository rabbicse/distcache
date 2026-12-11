// This file serves the Connect page (/connect): copy-paste snippets that
// connect an application to this server, one panel per language, framework
// and tool. The snippets themselves live in connect_snippets.go; this file
// works out the address, user and mode they are filled with.
//
// The page never contains the password: every snippet reads it from the
// DISTCACHE_PASSWORD environment variable.

package web

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

// connectView is the data for the connect template.
type connectView struct {
	Target  connTarget
	Langs   []connLang // every panel, in picker order
	Groups  []connGroup
	Current string // id of the panel shown first
}

// connGroup is one heading of the language picker.
type connGroup struct {
	Name  string
	Langs []connLang
}

// connTarget is what the snippets connect to. Host and User are validated
// (see connHost and connUser), so they are safe inside a string literal of
// any snippet language; the template still HTML-escapes them.
type connTarget struct {
	Host    string // host name or IP address, IPv6 without brackets
	Port    int
	User    string // ACL user to name in snippets; "" for the default user
	Auth    bool   // the server requires a password
	Cluster bool   // the server runs in cluster mode
}

// Addr returns host:port, with brackets around an IPv6 host.
func (t connTarget) Addr() string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

// URLHost returns the host as written inside a URL, bracketed for IPv6.
func (t connTarget) URLHost() string {
	if strings.Contains(t.Host, ":") {
		return "[" + t.Host + "]"
	}
	return t.Host
}

// PortText returns the port as a decimal string.
func (t connTarget) PortText() string { return strconv.Itoa(t.Port) }

// connDefaultLang is the panel shown when the request names none.
const connDefaultLang = "go"

// handleConnect renders the Connect page. ?lang= picks the panel shown
// first; connect.js also restores the last choice from localStorage.
func (c *Console) handleConnect(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	t := c.connTarget(r, s)
	langs := connLangs(t)
	cur := r.URL.Query().Get("lang")
	if _, ok := findLang(langs, cur); !ok {
		cur = connDefaultLang
	}
	v := &connectView{Target: t, Langs: langs, Groups: groupLangs(langs), Current: cur}
	p := page{Title: "Connect your app", Active: "connect", Insecure: c.insecure(), Connect: v}
	if s != nil {
		p.setSession(s)
	}
	c.render(w, http.StatusOK, "layout.html", p)
}

// connTarget works out the address, user and mode for the snippets.
func (c *Console) connTarget(r *http.Request, s *session) connTarget {
	t := connTarget{Host: c.connHost(r), Port: c.connPort(), Cluster: c.clusterOn(), Auth: c.authRequired()}
	if s != nil {
		t.User = connUser(s.user)
	}
	return t
}

// connPort returns the RESP port: the bound one when the server is running
// (it differs from the config for port 0), else the configured one.
func (c *Console) connPort() int {
	if c.srv != nil {
		if _, p, err := net.SplitHostPort(c.srv.Addr()); err == nil {
			if n, err := strconv.Atoi(p); err == nil && n > 0 {
				return n
			}
		}
	}
	if c.cfg.Port > 0 {
		return c.cfg.Port
	}
	return 7390
}

// connHost returns the host clients should dial. A server bound to one
// specific address is reached there; a wildcard bind is reached the way the
// browser reached the console, so the Host header is used when it is a
// valid host name or IP address. Anything else falls back to 127.0.0.1.
func (c *Console) connHost(r *http.Request) string {
	if b, ok := specificBind(c.cfg.Bind); ok {
		// A loopback bind is reached as "localhost" just as well, and that
		// is what the browser used.
		if a, err := netip.ParseAddr(b); err != nil || !a.IsLoopback() || !strings.EqualFold(requestHost(r.Host), "localhost") {
			return b
		}
	}
	if h := requestHost(r.Host); h != "" {
		return h
	}
	return "127.0.0.1"
}

// specificBind returns the first bind address when no bind address is a
// wildcard ("0.0.0.0", "::", "*"). A leading "-" (optional address, as in
// redis.conf) is dropped.
func specificBind(binds []string) (string, bool) {
	var first string
	for _, b := range binds {
		b = strings.TrimPrefix(b, "-")
		switch b {
		case "", "0.0.0.0", "::", "*", "::*":
			return "", false
		}
		if first == "" {
			first = b
		}
	}
	if _, err := netip.ParseAddr(first); err != nil {
		return "", false
	}
	return first, true
}

// requestHost returns the host part of a Host header (port stripped,
// brackets removed) when it is an IP address or a DNS name, and "" when it
// is anything else. The header is client-supplied, so this is the only
// gate between it and the snippets.
func requestHost(hostport string) string {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	} else if strings.Count(hostport, ":") == 1 {
		return "" // a colon that is not a valid port separator
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" {
			return ""
		}
		return a.Unmap().String()
	}
	if validDNSName(host) {
		return strings.ToLower(host)
	}
	return ""
}

// validDNSName reports whether s is a host name made of letters, digits and
// hyphens in dot-separated labels of 1 to 63 characters.
func validDNSName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}

// connUser returns the ACL user to name in snippets: "" for the default
// user and for names with characters that would need quoting in some
// snippet language (those users fill the name in themselves).
func connUser(u string) string {
	if u == "" || u == "default" || len(u) > 64 {
		return ""
	}
	for i := 0; i < len(u); i++ {
		ch := u[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch == '.') {
			return ""
		}
	}
	return u
}

// findLang returns the panel with the given id.
func findLang(langs []connLang, id string) (connLang, bool) {
	for _, l := range langs {
		if l.ID == id {
			return l, true
		}
	}
	return connLang{}, false
}

// groupLangs splits the panels by their Group, keeping order.
func groupLangs(langs []connLang) []connGroup {
	var out []connGroup
	for _, l := range langs {
		if n := len(out); n > 0 && out[n-1].Name == l.Group {
			out[n-1].Langs = append(out[n-1].Langs, l)
			continue
		}
		out = append(out, connGroup{Name: l.Group, Langs: []connLang{l}})
	}
	return out
}
