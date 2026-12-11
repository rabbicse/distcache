// This file serves the console's built-in docs: Getting started
// (/docs/start), the guide index (/docs) and one short page per guide
// (/docs/{slug}). The text is hand-written in templates/docs.html and
// templates/docs_guides.html, condensed from docs/guides/*.md; each page
// links to its full guide on GitHub. Code blocks reuse the Connect page's
// snippet block and copy script, and are filled with the same host and port
// detection (connect.go). No page renders the password: commands read it
// from DISTCACHE_PASSWORD.

package web

import (
	"net"
	"net/http"
	"strconv"
)

// docGuide is one entry of the guide index.
type docGuide struct {
	Slug    string // URL path element: /docs/{Slug}
	Title   string
	Summary string // one line for the index
	Source  string // full guide on GitHub
}

// docsSource is the GitHub folder of the full guides.
const docsSource = "https://github.com/rabbicse/distcache/blob/master/docs/"

// docGuides lists the guide pages in index order. Each Slug has a matching
// {{define "guide-<slug>"}} in templates/docs_guides.html.
var docGuides = []docGuide{
	{"persistence", "Persistence and memory", "Snapshots, the append-only file, backups and maxmemory.", docsSource + "guides/03-deployment.md"},
	{"security", "Security", "Passwords, ACL users, protected mode and TLS for the console.", docsSource + "guides/05-security.md"},
	{"cluster", "Cluster", "Shard keys across nodes with automatic failover.", docsSource + "guides/07-cluster.md"},
	{"compression", "Compression", "Smaller snapshots and replica syncs with rdbcompression.", docsSource + "guides/03-deployment.md#compressed-snapshots"},
	{"vectors", "Vector search", "Store embeddings and find the nearest ones with VADD and VSIM.", "https://github.com/rabbicse/distcache#vector-search-for-ai-apps"},
	{"cli", "Command-line client", "distcache-cli: connect, run commands, passwords and cluster mode.", docsSource + "guides/04-cli.md"},
}

// docsView is the data for the docs templates.
type docsView struct {
	// Page is "start", "index" or a guide slug.
	Page   string
	Target connTarget
	Guides []docGuide
	Guide  docGuide   // the guide shown when Page is a slug
	Langs  []connLang // Getting started's language links
	// WebURL is the console's own address as the browser reached it.
	WebURL string
}

// findGuide returns the guide with the given slug.
func findGuide(slug string) (docGuide, bool) {
	for _, g := range docGuides {
		if g.Slug == slug {
			return g, true
		}
	}
	return docGuide{}, false
}

// docSnip builds a copyable block for the docs templates (template func
// "snip"). The id must be unique on the page.
func docSnip(id, title, code string) connBlock {
	return connBlock{ID: "doc-" + id, Title: title, Code: code}
}

// handleDocsIndex renders the guide index.
func (c *Console) handleDocsIndex(w http.ResponseWriter, r *http.Request) {
	c.renderDocs(w, r, http.StatusOK, "Guides", &docsView{Page: "index"})
}

// handleDocsStart renders Getting started.
func (c *Console) handleDocsStart(w http.ResponseWriter, r *http.Request) {
	c.renderDocs(w, r, http.StatusOK, "Getting started", &docsView{Page: "start"})
}

// handleDocsGuide renders one guide, or a 404 for an unknown slug.
func (c *Console) handleDocsGuide(w http.ResponseWriter, r *http.Request) {
	g, ok := findGuide(r.PathValue("slug"))
	if !ok {
		c.notFound(w, r)
		return
	}
	c.renderDocs(w, r, http.StatusOK, g.Title, &docsView{Page: g.Slug, Guide: g})
}

// renderDocs fills the shared fields and renders a docs page.
func (c *Console) renderDocs(w http.ResponseWriter, r *http.Request, status int, title string, v *docsView) {
	s := sessionOf(r)
	v.Target = c.connTarget(r, s)
	v.Guides = docGuides
	v.Langs = connLangs(v.Target)
	scheme := "http"
	if c.isHTTPS(r) {
		scheme = "https"
	}
	v.WebURL = scheme + "://" + c.webHost(r, v.Target)
	p := page{Title: title, Active: "docs", Insecure: c.insecure(), Docs: v}
	if s != nil {
		p.setSession(s)
	}
	c.render(w, status, "layout.html", p)
}

// webHost returns host:port of the console as the browser reached it. The
// host is validated like the snippet host (falling back to it) and the port
// must be numeric (falling back to web-port), so nothing unchecked from the
// Host header reaches the page.
func (c *Console) webHost(r *http.Request, t connTarget) string {
	host := requestHost(r.Host)
	if host == "" {
		host = t.Host
	}
	port := c.cfg.WebPort
	if _, p, err := net.SplitHostPort(r.Host); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
			port = n
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}
