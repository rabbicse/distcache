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
	// Sections lists the page's <h2 id> headings in order, for the outline
	// beside the page and the index card. Each ID must exist in the guide's
	// template (docs_test.go checks it).
	Sections []docSection
}

// docSection is one heading of a guide page.
type docSection struct {
	ID    string // the heading's id, the outline's #fragment
	Title string // the heading text
}

// docsSource is the GitHub folder of the full guides.
const docsSource = "https://github.com/rabbicse/distcache/blob/master/docs/"

// gettingStartedSource is the full getting-started guide on GitHub.
const gettingStartedSource = docsSource + "getting-started/README.md"

// docGuides lists the guide pages in index order. Each Slug has a matching
// {{define "guide-<slug>"}} in templates/docs_guides.html.
var docGuides = []docGuide{
	{Slug: "persistence", Title: "Persistence and memory", Summary: "Snapshots, the append-only file, backups and maxmemory.", Source: docsSource + "guides/03-deployment.md",
		Sections: []docSection{{"snapshot", "Snapshots"}, {"aof", "Append-only file"}, {"backup", "Backups"}, {"memory", "maxmemory"}}},
	{Slug: "security", Title: "Security", Summary: "Passwords, ACL users, protected mode and TLS for the console.", Source: docsSource + "guides/05-security.md",
		Sections: []docSection{{"defaults", "Defaults"}, {"password", "Setting the password"}, {"acl", "ACL users"}, {"tls", "TLS"}, {"checklist", "Checklist"}}},
	{Slug: "cluster", Title: "Cluster", Summary: "Shard keys across nodes with automatic failover.", Source: docsSource + "guides/07-cluster.md",
		Sections: []docSection{{"start", "Start the nodes"}, {"create", "Create the cluster"}, {"clients", "Clients"}}},
	{Slug: "compression", Title: "Compression", Summary: "Smaller snapshots and replica syncs with rdbcompression.", Source: docsSource + "guides/03-deployment.md#compressed-snapshots",
		Sections: []docSection{{"tradeoff", "The trade-off"}, {"compat", "Compatibility"}}},
	{Slug: "vectors", Title: "Vector search", Summary: "Store embeddings and find the nearest ones with VADD and VSIM.", Source: "https://github.com/rabbicse/distcache#vector-search-for-ai-apps",
		Sections: []docSection{{"add", "Add items"}, {"search", "Search"}}},
	{Slug: "cli", Title: "Command-line client", Summary: "distcache-cli: connect, run commands, passwords and cluster mode.", Source: docsSource + "guides/04-cli.md",
		Sections: []docSection{{"get", "Get it"}, {"connect", "Connect"}, {"run", "One command, or many"}, {"cluster", "Cluster mode"}}},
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
	// StartSource is the full getting-started guide on GitHub.
	StartSource string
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
// "snip"). The id must be unique on the page. An optional fourth argument
// names the code's language for the label strip and the highlighter
// (static/highlight.js), such as "shell", "redis" or "conf".
func docSnip(id, title, code string, lang ...string) connBlock {
	b := connBlock{ID: "doc-" + id, Title: title, Code: code}
	if len(lang) > 0 {
		b.Lang = lang[0]
	}
	return b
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
	v.StartSource = gettingStartedSource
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
