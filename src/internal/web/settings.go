// The Settings page (GET /settings): the settings an operator changes most,
// in cards by topic, each with a control fitted to its value (a toggle, a
// choice, a size with units, a bounded number or text). Which settings show,
// whether they can change at run time and the kind of control come from the
// config parameter table (config.Config.Info), so a setting this build does
// not register never shows, and one that is registered later appears in its
// card. Settings this build accepts only for redis.conf compatibility (they
// store a value and do nothing) are left out; the page counts them and points
// to Server › Config, which lists everything. A change goes through the Server pages' confirm step
// (prepareServerAction): POST /settings/action shows the exact CONFIG SET,
// Confirm runs it, and the card then re-renders from the live value.

package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// settingSpec places one setting, or every setting with a name prefix, on
// the Settings page. The kind fields are hints for a setting the table
// registers as plain text (ones registered without a typed helper, and
// compatibility settings a later build may implement); a more specific kind
// in the table wins.
type settingSpec struct {
	// name is the setting's name, or a prefix ending in "*" that adds the
	// group's other registered settings with that prefix (compatibility
	// settings, which have no effect, are skipped).
	name string
	// help is one plain-English line under the name.
	help string
	// unit labels a number: "ms", "µs", "seconds", "entries".
	unit string
	// kind and options hint the control when the table says KindText.
	kind    config.ParamKind
	options []string
	// readOnly shows the setting read-only here even when CONFIG SET could
	// change it.
	readOnly bool
}

// settingsGroupSpec is one card of the Settings page.
type settingsGroupSpec struct {
	// id names the card in element ids and in POST /settings/action.
	id, title, intro string
	// clusterOnly cards show only in cluster mode.
	clusterOnly bool
	// password adds the change-password form (requirepass).
	password bool
	// aclLink adds the links to the ACL commands and the security guide.
	aclLink  bool
	settings []settingSpec
}

// settingsFileCard is the card name of the page-level "Save to config file"
// action, which has no group of its own.
const settingsFileCard = "file"

// securityGuideURL is the security guide the Security card links to.
const securityGuideURL = "https://github.com/rabbicse/distcache/blob/master/docs/guides/05-security.md"

// settingsGroups are the Settings page's cards, in page order.
var settingsGroups = []settingsGroupSpec{
	{id: "memory", title: "Memory and eviction", intro: "How much data the server keeps and what it drops when full.", settings: []settingSpec{
		{name: "maxmemory", help: "Most memory the data may use. 0 means no limit."},
		{name: "maxmemory-policy", help: "What happens at the limit: refuse writes (noeviction) or evict keys."},
		{name: "maxmemory-samples", help: "Keys sampled for each eviction. More is more precise and slower.", unit: "keys"},
		{name: "lazyfree-lazy-user-del", help: "DEL frees large values in the background, like UNLINK.", kind: config.KindBool},
		{name: "lazyfree-lazy-eviction", help: "Free evicted values in the background.", kind: config.KindBool},
		{name: "lazyfree-lazy-expire", help: "Free expired values in the background.", kind: config.KindBool},
		{name: "lazyfree-lazy-server-del", help: "Free values the server deletes itself in the background.", kind: config.KindBool},
		{name: "lazyfree-lazy-user-flush", help: "FLUSHDB and FLUSHALL run asynchronously by default.", kind: config.KindBool},
		{name: "lazyfree-*"},
	}},
	{id: "persistence", title: "Persistence", intro: "Snapshots and the append-only file.", settings: []settingSpec{
		{name: "appendonly", help: "Log every write to the append-only file, replayed at startup."},
		{name: "appendfsync", help: "When the append-only file is flushed to disk: always, every second, or left to the OS."},
		{name: "save", help: "Snapshot rules as seconds and changes pairs, such as 3600 1 300 100. Empty turns them off."},
		{name: "rdbcompression", help: "Compress snapshot files."},
		{name: "auto-aof-rewrite-percentage", help: "Rewrite the append-only file when it grows by this percentage.", unit: "%", kind: config.KindInt},
		{name: "auto-aof-rewrite-min-size", help: "Smallest append-only file that is rewritten automatically.", kind: config.KindMemory},
		{name: "auto-aof-rewrite-*"},
	}},
	{id: "compression", title: "Value compression", intro: "Compress large values in memory.", settings: []settingSpec{
		{name: "value-compression", help: "Compress values above the minimum size.", kind: config.KindBool},
		{name: "value-compression-algorithm", help: "The codec for new values.", kind: config.KindEnum, options: []string{"lz4", "deflate"}},
		{name: "value-compression-min-size", help: "Values smaller than this stay uncompressed.", kind: config.KindMemory},
		{name: "value-compression-keys", help: "Key patterns to compress, separated by spaces. Empty means every key."},
		{name: "value-compression-*"},
	}},
	{id: "slowlog", title: "Slow log and latency", intro: "Which commands are recorded as slow.", settings: []settingSpec{
		{name: "slowlog-log-slower-than", help: "Record commands slower than this. -1 turns the slow log off, 0 records every command.", unit: "µs"},
		{name: "slowlog-max-len", help: "Most entries the slow log keeps.", unit: "entries"},
		{name: "latency-monitor-threshold", help: "Record events slower than this for LATENCY. 0 turns it off.", unit: "ms", kind: config.KindInt},
	}},
	{id: "clients", title: "Clients and limits", intro: "Connections and the memory each one may hold.", settings: []settingSpec{
		{name: "maxclients", help: "Most connected clients.", unit: "clients"},
		{name: "timeout", help: "Close a client idle this long. 0 never closes one.", unit: "seconds"},
		{name: "tcp-keepalive", help: "Interval of TCP keepalive probes. 0 turns them off.", unit: "seconds"},
		{name: "client-output-buffer-limit", help: "Per class: hard limit, soft limit and soft seconds, such as pubsub 32mb 8mb 60."},
	}},
	{id: "security", title: "Security", intro: "Who may connect.", password: true, aclLink: true, settings: []settingSpec{
		{name: "protected-mode", help: "Without a password, accept only clients on this machine.", readOnly: true},
	}},
	{id: "replication", title: "Replication", intro: "Replicas and the backlog that lets them catch up.", settings: []settingSpec{
		{name: "replica-read-only", help: "A replica refuses writes from its clients."},
		{name: "min-replicas-to-write", help: "Refuse writes unless this many replicas are connected.", unit: "replicas", kind: config.KindInt},
		{name: "min-replicas-max-lag", help: "A replica counts as connected only if it answered within this time.", unit: "seconds", kind: config.KindInt},
		{name: "min-replicas-*"},
		{name: "repl-backlog-size", help: "History kept so a replica that reconnects can resume without a full sync."},
		{name: "repl-backlog-ttl", help: "Free the backlog after no replica has been connected for this long.", unit: "seconds"},
	}},
	{id: "cluster", title: "Cluster", intro: "This node's part in the cluster.", clusterOnly: true, settings: []settingSpec{
		{name: "cluster-node-timeout", help: "A node unreachable this long is considered failing.", unit: "ms"},
		{name: "cluster-require-full-coverage", help: "Refuse queries while some slot has no node."},
		{name: "cluster-replica-no-failover", help: "This replica never takes over from its primary on its own."},
		{name: "cluster-announce-ip", help: "Address announced to the other nodes. Empty uses the detected one."},
		{name: "cluster-announce-port", help: "Client port announced to the other nodes. 0 uses the real one."},
		{name: "cluster-announce-bus-port", help: "Bus port announced to the other nodes. 0 uses the real one."},
		{name: "cluster-port", help: "Port of the cluster bus. 0 means the client port plus 10000."},
		{name: "cluster-*"},
	}},
	{id: "performance", title: "Performance", intro: "How the server spreads work over CPU cores.", settings: []settingSpec{
		{name: "threads", help: "Worker threads.", kind: config.KindInt},
		{name: "io-threads", help: "Threads that read and write client sockets.", kind: config.KindInt},
		{name: "shards", help: "Keyspace shards that commands lock independently."},
		{name: "expected-keys", help: "Keys the keyspace is sized for at startup, so inserts do not grow it. 0 grows as keys arrive.", unit: "keys", kind: config.KindInt},
		{name: "hz", help: "Background task frequency: expiry, timeouts, eviction.", unit: "per second"},
		{name: "reply-coalesce", help: "Batch replies to pipelined commands into fewer writes.", kind: config.KindBool},
		{name: "repl-write-coalesce", help: "Batch writes to replicas into fewer packets.", kind: config.KindBool},
		{name: "net-mode", help: "How client connections are served."},
		{name: "loop-slow-handoff-us", help: "With net-mode epoll, a client whose command ran longer than this leaves its event loop. 0 turns it off.", unit: "µs", kind: config.KindInt},
	}},
}

// settingsGroupByID returns the card spec called id.
func settingsGroupByID(id string) (settingsGroupSpec, bool) {
	i := slices.IndexFunc(settingsGroups, func(g settingsGroupSpec) bool { return g.id == id })
	if i < 0 {
		return settingsGroupSpec{}, false
	}
	return settingsGroups[i], true
}

// settingsCardID and settingsPanelID are the element ids of card id and of
// its confirm panel.
func settingsCardID(id string) string  { return "settings-" + id }
func settingsPanelID(id string) string { return "settings-panel-" + id }

// Controls a setting row can show.
const (
	controlToggle = "toggle"
	controlSelect = "select"
	controlSize   = "size"
	controlNumber = "number"
	controlText   = "text"
)

// sizeUnit is a unit of a size control and its byte count.
type sizeUnit struct {
	name string
	mul  int64
}

// sizeUnits are the units of a size control, largest first, with their byte
// counts (binary, as CONFIG SET reads them).
var sizeUnits = []sizeUnit{{"gb", 1 << 30}, {"mb", 1 << 20}, {"kb", 1 << 10}, {"b", 1}}

// settingsView is the data for the "settings" template.
type settingsView struct {
	Groups []settingsGroup
	// ConfigFile is the file CONFIG REWRITE writes; "" without one.
	ConfigFile string
	// CanRewrite is true when the user may run CONFIG REWRITE.
	CanRewrite bool
	// HiddenCompat counts the settings left out because this build accepts
	// them only for redis.conf compatibility.
	HiddenCompat int
	// Error is why the settings could not be read, "" on success.
	Error string
}

// settingsGroup is one card as the page shows it.
type settingsGroup struct {
	ID, Title, Intro string
	// CardID and PanelID are its element ids.
	CardID, PanelID string
	Rows            []settingRow
	// Password is the change-password row, nil when the card has none or
	// requirepass is not registered.
	Password *settingRow
	// ACLLink adds the ACL and security guide links; ACLConsole opens
	// ACL LIST in the console.
	ACLLink    bool
	ACLConsole string
	GuideURL   string
	// CanSet is false when the user may not run CONFIG SET: every row is
	// then read-only.
	CanSet bool
	// Flash is the message shown after a change applied, "" otherwise;
	// FlashSave offers Save to config file under it.
	Flash     string
	FlashSave bool
	// hidden counts the compatibility-only settings the card left out.
	hidden int
}

// settingRow is one setting as a card shows it.
type settingRow struct {
	Name, Help, Unit string
	// Control is toggle, select, size, number or text.
	Control string
	// Value is the raw live value, for the input; Shown is it for display
	// (humanized for a size). A secret's Value is always "".
	Value, Shown string
	// On is the toggle's state; Options the choices of a select.
	On      bool
	Options []string
	// Min and Max bound a number input; "" when unbounded.
	Min, Max string
	// SizeNum and SizeUnit split a size into the number and unit inputs.
	SizeNum, SizeUnit string
	// ReadOnly rows show the value with Badge and Why instead of a form.
	ReadOnly   bool
	Badge, Why string
}

// Badges and reasons of read-only rows.
const (
	badgeRestart    = "restart needed"
	badgeReadOnly   = "read-only"
	whyRestart      = "Set it in the config file or on the command line; it applies at the next start."
	whyProtectedSet = "Set it in the config file; the console may not change it."
	whyHere         = "Change it in the config file, or with CONFIG SET from distcache-cli."
	whyNoPermission = "Your user may not run CONFIG SET."
)

// handleSettings renders the Settings page.
func (c *Console) handleSettings(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	var v settingsView
	err := s.withData(func(db *server.Session) error {
		v = c.settingsView(db, s.user, c.clusterOn())
		return nil
	})
	if err != nil {
		if errors.Is(err, errNoSession) {
			c.renderError(w, http.StatusServiceUnavailable, "The console has no server attached.")
			return
		}
		c.log.Warn("web settings page", "err", err)
		c.renderError(w, http.StatusInternalServerError, "The page could not be read.")
		return
	}
	p := page{Title: "Settings", Active: "settings", Insecure: c.insecure(), Settings: &v}
	p.setSession(s)
	c.render(w, http.StatusOK, "layout.html", p)
}

// settingsView reads the live settings through d and builds every card that
// has a setting this build registers. user is the ACL user the browser logged
// in as; clusterOn shows the cluster-only cards.
func (c *Console) settingsView(d *server.Session, user string, clusterOn bool) settingsView {
	values, err := readSettings(d)
	if err != nil {
		if isNoPerm(err.Error()) {
			return settingsView{Error: "Your user may not read the server settings (CONFIG GET)."}
		}
		c.log.Warn("web settings read", "err", err)
		return settingsView{Error: "The settings could not be read."}
	}
	canSet := c.userCan(user, "CONFIG", "SET", "maxmemory", "0")
	v := settingsView{ConfigFile: c.cfg.ConfigFile, CanRewrite: c.userCan(user, "CONFIG", "REWRITE")}
	for _, g := range settingsGroups {
		if g.clusterOnly && !clusterOn {
			continue
		}
		sg, ok := c.settingsGroup(g, values, canSet)
		v.HiddenCompat += sg.hidden
		if ok {
			v.Groups = append(v.Groups, sg)
		}
	}
	return v
}

// readSettings returns every setting CONFIG GET * lists through d. A secret
// is replaced by "(set)" or "(not set)" here, so its value never travels
// further.
func readSettings(d *server.Session) (map[string]string, error) {
	r, err := d.Exec("CONFIG", "GET", "*")
	if e := replyErr(r, err); e != nil {
		if err != nil {
			return nil, err
		}
		return nil, errors.New(string(r.Str))
	}
	out := make(map[string]string, len(r.Elems)/2)
	for i := 0; i+1 < len(r.Elems); i += 2 {
		name, value := string(r.Elems[i].Str), string(r.Elems[i+1].Str)
		if secretConfig(name) {
			value = configShown(name, value)
		}
		out[name] = value
	}
	return out, nil
}

// userCan reports whether the ACL user may run args, asked through ACL
// DRYRUN on a hidden session. When the check itself fails (the console's own
// session may not run ACL) it answers true: the server still checks the
// command when it runs, and shows its refusal in the card.
func (c *Console) userCan(user string, args ...string) bool {
	if c.srv == nil {
		return false
	}
	if user == "" {
		user = defaultUser
	}
	d := c.newHiddenSession()
	defer d.Close()
	v, err := d.Exec(append([]string{"ACL", "DRYRUN", user}, args...)...)
	if err != nil || isErrReply(v) {
		return true
	}
	return v.Type == '+'
}

// settingsGroup builds card g from the live values; ok is false when none of
// its settings is shown, so the card is left out. The card's hidden field
// counts the compatibility-only settings it left out.
func (c *Console) settingsGroup(g settingsGroupSpec, values map[string]string, canSet bool) (settingsGroup, bool) {
	sg := settingsGroup{ID: g.id, Title: g.title, Intro: g.intro, CardID: settingsCardID(g.id), PanelID: settingsPanelID(g.id), CanSet: canSet}
	seen := map[string]bool{}
	add := func(sp settingSpec) {
		info, ok := c.cfg.Info(sp.name)
		value, listed := values[info.Name]
		if !ok || !listed || seen[info.Name] {
			return
		}
		if info.Ignored {
			// Accepted for redis.conf compatibility only: it has no
			// effect, so it is counted, not shown.
			seen[info.Name] = true
			sg.hidden++
			return
		}
		seen[info.Name] = true
		sg.Rows = append(sg.Rows, buildSettingRow(sp, info, value, canSet))
	}
	for _, sp := range g.settings {
		prefix, isPrefix := strings.CutSuffix(sp.name, "*")
		if !isPrefix {
			add(sp)
			continue
		}
		for _, n := range c.cfg.Names(prefix) {
			if info, _ := c.cfg.Info(n); !info.Ignored && !seen[n] {
				add(settingSpec{name: n})
			}
		}
	}
	if g.password {
		if info, ok := c.cfg.Info("requirepass"); ok {
			row := settingRow{Name: info.Name, Help: "The password of the default user. Clients, and this console, sign in with the new one.", Shown: values[info.Name]}
			if row.Shown == "" {
				row.Shown = "(not set)"
			}
			if !canSet {
				row.ReadOnly, row.Badge, row.Why = true, badgeReadOnly, whyNoPermission
			}
			sg.Password = &row
		}
	}
	if g.aclLink {
		sg.ACLLink, sg.ACLConsole, sg.GuideURL = true, consoleLink([]string{"ACL", "LIST"}), securityGuideURL
	}
	return sg, len(sg.Rows) > 0 || sg.Password != nil
}

// buildSettingRow is the row of one registered setting: its control from the
// table's kind (or the spec's hint) and, when it cannot change here, why.
func buildSettingRow(sp settingSpec, info config.ParamInfo, value string, canSet bool) settingRow {
	row := settingRow{Name: info.Name, Help: sp.help, Unit: sp.unit, Value: value, Shown: value}
	kind, options := info.Kind, info.Options
	if kind == config.KindText && sp.kind != config.KindText {
		kind, options = sp.kind, sp.options
	}
	switch kind {
	case config.KindBool:
		row.Control, row.On = controlToggle, strings.EqualFold(value, "yes")
	case config.KindEnum:
		row.Control, row.Options = controlSelect, options
		if !slices.Contains(options, value) {
			// Show the live value even if the list does not know it.
			row.Options = append(slices.Clone(options), value)
		}
	case config.KindMemory:
		row.Control = controlSize
		row.SizeNum, row.SizeUnit, row.Shown = humanSize(value)
	case config.KindInt:
		row.Control = controlNumber
		if info.Min != 0 || info.Max != 0 {
			row.Min, row.Max = strconv.FormatInt(info.Min, 10), strconv.FormatInt(info.Max, 10)
		}
	default:
		row.Control = controlText
	}
	if row.Shown == "" {
		row.Shown = "(empty)"
	}
	switch {
	case info.Protected:
		row.ReadOnly, row.Badge, row.Why = true, badgeReadOnly, whyProtectedSet
	case !info.Mutable:
		row.ReadOnly, row.Badge, row.Why = true, badgeRestart, whyRestart
	case sp.readOnly:
		row.ReadOnly, row.Badge, row.Why = true, badgeReadOnly, whyHere
	case !canSet:
		row.ReadOnly, row.Badge, row.Why = true, badgeReadOnly, whyNoPermission
	}
	return row
}

// humanSize splits a byte count into the largest unit that divides it
// exactly, and returns the display text: "2gb (2147483648 bytes)". A value
// that is not a byte count is returned as it is, in bytes.
func humanSize(value string) (num, unit, shown string) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return value, "b", value
	}
	if n == 0 {
		return "0", "b", "0"
	}
	for _, u := range sizeUnits {
		if n%u.mul == 0 {
			num = strconv.FormatInt(n/u.mul, 10)
			if u.name == "b" {
				return num, u.name, num + " bytes"
			}
			return num, u.name, num + u.name + " (" + value + " bytes)"
		}
	}
	return value, "b", value // unreachable: 1 divides every n
}

// settingsSpecFor finds the spec that places the registered setting name on
// card g, and whether there is one: an exact entry, or a prefix entry that
// covers it.
func (c *Console) settingsSpecFor(g settingsGroupSpec, name string) (settingSpec, bool) {
	for _, sp := range g.settings {
		if sp.name == name {
			return sp, true
		}
	}
	for _, sp := range g.settings {
		if prefix, ok := strings.CutSuffix(sp.name, "*"); ok && strings.HasPrefix(name, prefix) {
			if info, _ := c.cfg.Info(name); !info.Ignored {
				return settingSpec{name: name}, true
			}
		}
	}
	return settingSpec{}, false
}

// handleSettingsAction prepares a change made on the Settings page: CONFIG
// SET of one setting of a card, or CONFIG REWRITE. It turns the card's form
// into the plain value (a toggle's yes or no, a size's number and unit) and
// hands it to prepareServerAction, which shows the confirm panel; it runs
// nothing.
func (c *Console) handleSettingsAction(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	card := r.PostFormValue("card")
	ch := edit.Change{Kind: edit.Kind(r.PostFormValue("kind")), Args: map[string]string{}, Nonce: randomToken()}
	switch ch.Kind {
	case edit.KindConfigRewrite:
		card = settingsFileCard
	case edit.KindConfigSet:
		value, msg := c.settingsValue(r, card)
		if msg != "" {
			c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: msg})
			return
		}
		ch.Args["name"], ch.Args["value"] = strings.ToLower(r.PostFormValue("name")), value
	default:
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Unknown settings action"})
		return
	}
	c.prepareServerAction(w, s, ch, card)
}

// settingsValue returns the CONFIG SET value posted for a setting of card, or
// the message that refuses it: the setting is not on that card or is
// read-only there, the size unit is unknown, or the two passwords differ.
func (c *Console) settingsValue(r *http.Request, card string) (value, msg string) {
	const notHere = "This setting can't be changed on the Settings page."
	g, ok := settingsGroupByID(card)
	if !ok || (g.clusterOnly && !c.clusterOn()) {
		return "", "Unknown settings card"
	}
	name := strings.ToLower(r.PostFormValue("name"))
	info, ok := c.cfg.Info(name)
	if !ok {
		return "", notHere
	}
	vals := r.PostForm["value"]
	if len(vals) == 0 {
		return "", "No value given."
	}
	// A toggle posts a hidden "no" and, when on, a "yes" after it.
	value = strings.ReplaceAll(vals[len(vals)-1], "\r\n", "\n")
	if g.password && name == "requirepass" {
		if value != r.PostFormValue("repeat") {
			return "", "The two passwords don't match."
		}
		return value, ""
	}
	sp, ok := c.settingsSpecFor(g, name)
	if !ok || sp.readOnly || info.Protected || !info.Mutable {
		return "", notHere
	}
	if unit, has := r.PostForm["unit"]; has {
		u := unit[0]
		if !slices.ContainsFunc(sizeUnits, func(su sizeUnit) bool { return su.name == u }) {
			return "", "Unknown size unit."
		}
		// A value typed with its own unit (2gb) keeps it; a bare number
		// takes the chosen one.
		value = strings.TrimSpace(value)
		if u != "b" && value != "" && !strings.ContainsFunc(value, unicode.IsLetter) {
			value += u
		}
	}
	return value, ""
}

// settingsApplied answers a confirmed Settings change that ran: a CONFIG SET
// re-renders its card from the live values with a note of what changed, and
// a CONFIG REWRITE says where the settings were saved.
func (c *Console) settingsApplied(w http.ResponseWriter, s *session, pp pendingPlan) {
	if pp.card == settingsFileCard {
		c.renderFragment(w, "edit-message", editMessage{Text: "Saved the running settings to " + c.cfg.ConfigFile + "."})
		return
	}
	g, ok := settingsGroupByID(pp.card)
	if !ok {
		c.renderFragment(w, "edit-message", editMessage{Text: "Done."})
		return
	}
	name := pp.plan.Commands[0][2]
	var v settingsView
	err := s.withData(func(db *server.Session) error {
		v = c.settingsView(db, s.user, c.clusterOn())
		return nil
	})
	if err != nil || v.Error != "" {
		c.renderFragment(w, "edit-message", editMessage{Text: "Done. Reload the page to see the new value."})
		return
	}
	i := slices.IndexFunc(v.Groups, func(sg settingsGroup) bool { return sg.ID == g.id })
	if i < 0 {
		c.renderFragment(w, "edit-message", editMessage{Text: "Done."})
		return
	}
	card := v.Groups[i]
	card.Flash = name + " changed."
	if secretConfig(name) {
		card.Flash = "Password changed. Clients must sign in with the new one."
	}
	card.FlashSave = v.ConfigFile != "" && v.CanRewrite
	w.Header().Set("HX-Retarget", "#"+card.CardID)
	w.Header().Set("HX-Reswap", "outerHTML")
	c.renderFragment(w, "settings-card", settingsCardView{Group: card, ConfigFile: v.ConfigFile})
}

// settingsCardView is the data for the "settings-card" template: one card
// and the config file name its Save button names.
type settingsCardView struct {
	Group      settingsGroup
	ConfigFile string
}

// Cards returns the page's cards wrapped for the "settings-card" template.
func (v settingsView) Cards() []settingsCardView {
	out := make([]settingsCardView, len(v.Groups))
	for i, g := range v.Groups {
		out[i] = settingsCardView{Group: g, ConfigFile: v.ConfigFile}
	}
	return out
}
