// Package auth holds the gateway's access control: the token file (bearer
// tokens stored as SHA-256 hashes, each with a key prefix, a channel prefix,
// allowed operations, a rate limit and an optional upstream ACL user), the
// per-token rate limiter and short-lived subscription tickets.
package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// Op is a set of allowed operations.
type Op uint8

// The operations a token can be granted.
const (
	OpRead Op = 1 << iota
	OpWrite
	OpPublish
	OpSubscribe
)

var opNames = map[string]Op{"read": OpRead, "write": OpWrite, "publish": OpPublish, "subscribe": OpSubscribe}

// String names the operations, comma-separated.
func (o Op) String() string {
	var parts []string
	for _, n := range []string{"read", "write", "publish", "subscribe"} {
		if o&opNames[n] != 0 {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, ",")
}

// File is the token file's JSON layout.
type File struct {
	Tokens []Entry `json:"tokens"`
}

// Entry is one token in the token file.
type Entry struct {
	// Name identifies the token in logs and keeps its rate-limit state
	// across reloads. Required, unique.
	Name string `json:"name"`
	// SHA256 is the hex SHA-256 of the bearer token. The token itself is
	// never stored.
	SHA256 string `json:"sha256"`
	// Subject replaces {sub} in the prefixes.
	Subject string `json:"subject,omitempty"`
	// KeyPrefix is prepended to every key the client names. {sub} and
	// {name} are replaced; other braces stay (a Redis hash tag such as
	// "{app:{sub}}:" keeps a subject's keys in one cluster slot).
	KeyPrefix string `json:"key_prefix,omitempty"`
	// ChannelPrefix is prepended to every channel; same placeholders.
	ChannelPrefix string `json:"channel_prefix,omitempty"`
	// Ops lists the allowed operations: read, write, publish, subscribe.
	Ops []string `json:"ops"`
	// Rate is the sustained requests per second (default 20) and Burst the
	// bucket size (default 2 * Rate, at least 1).
	Rate  float64 `json:"rate,omitempty"`
	Burst int     `json:"burst,omitempty"`
	// MaxSubscriptions caps the token's open event streams (default 4).
	MaxSubscriptions int `json:"max_subscriptions,omitempty"`
	// UpstreamUser is the DistCache ACL user this token's requests run as;
	// empty means the gateway's own upstream user. Its password comes from
	// UpstreamPasswordFile or the environment variable UpstreamPasswordEnv.
	UpstreamUser         string `json:"upstream_user,omitempty"`
	UpstreamPasswordFile string `json:"upstream_password_file,omitempty"`
	UpstreamPasswordEnv  string `json:"upstream_password_env,omitempty"`
}

// Grant is what a valid token allows.
type Grant struct {
	Name          string
	KeyPrefix     string
	ChannelPrefix string
	Ops           Op
	// Upstream is the identity to use upstream; nil means the gateway's.
	Upstream *upstream.Credentials
	// MaxSubscriptions caps concurrent event streams.
	MaxSubscriptions int
	// Streams counts the open event streams (shared across reloads).
	Streams *atomic.Int64

	hash    [sha256.Size]byte
	limiter *Bucket
}

// Allows reports whether the grant includes every operation in op.
func (g *Grant) Allows(op Op) bool { return g.Ops&op == op }

// Limiter returns the grant's rate limiter.
func (g *Grant) Limiter() *Bucket { return g.limiter }

// Store holds the loaded tokens. It is safe for concurrent use and can be
// reloaded while serving.
type Store struct {
	mu     sync.RWMutex
	byHash map[[sha256.Size]byte]*Grant
	byName map[string]*Grant
	path   string
}

// LoadFile reads and validates a token file.
func LoadFile(path string) (*Store, error) {
	s := &Store{path: path}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// NewStore builds a store from entries, for tests and embedding.
func NewStore(entries []Entry) (*Store, error) {
	s := &Store{}
	if err := s.install(entries); err != nil {
		return nil, err
	}
	return s, nil
}

// Reload re-reads the token file. On error the previous tokens stay. Rate
// limit state and stream counts carry over for tokens whose name and limits
// are unchanged.
func (s *Store) Reload() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("token file: %w", err)
	}
	var f File
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("token file %s: %w", s.path, err)
	}
	return s.install(f.Tokens)
}

// Len returns the number of tokens.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byHash)
}

// install validates entries and swaps them in.
func (s *Store) install(entries []Entry) error {
	byHash := map[[sha256.Size]byte]*Grant{}
	byName := map[string]*Grant{}
	s.mu.RLock()
	old := s.byName
	s.mu.RUnlock()
	for i, e := range entries {
		g, err := e.grant()
		if err != nil {
			return fmt.Errorf("token %d (%q): %w", i+1, e.Name, err)
		}
		if byName[g.Name] != nil {
			return fmt.Errorf("token %d: duplicate name %q", i+1, g.Name)
		}
		if byHash[g.hash] != nil {
			return fmt.Errorf("token %d (%q): duplicate sha256", i+1, g.Name)
		}
		if prev := old[g.Name]; prev != nil {
			g.Streams = prev.Streams
			if prev.limiter.Same(g.limiter) {
				g.limiter = prev.limiter
			}
		}
		byHash[g.hash] = g
		byName[g.Name] = g
	}
	s.mu.Lock()
	s.byHash, s.byName = byHash, byName
	s.mu.Unlock()
	return nil
}

// Lookup returns the grant for a bearer token. The token is hashed and the
// stored hash compared in constant time; the map lookup itself is keyed by
// that hash, which tells an attacker nothing about valid tokens.
func (s *Store) Lookup(token string) (*Grant, bool) {
	if token == "" {
		return nil, false
	}
	h := sha256.Sum256([]byte(token))
	s.mu.RLock()
	g := s.byHash[h]
	s.mu.RUnlock()
	if g == nil || subtle.ConstantTimeCompare(g.hash[:], h[:]) != 1 {
		return nil, false
	}
	return g, true
}

// ByName returns the grant named name, for tickets.
func (s *Store) ByName(name string) (*Grant, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g, ok := s.byName[name]
	return g, ok
}

// grant validates an entry.
func (e Entry) grant() (*Grant, error) {
	if e.Name == "" {
		return nil, errors.New("name is required")
	}
	if !safeText(e.Name) {
		return nil, errors.New("name must be printable text")
	}
	raw, err := hex.DecodeString(strings.ToLower(e.SHA256))
	if err != nil || len(raw) != sha256.Size {
		return nil, errors.New("sha256 must be 64 hex digits (the SHA-256 of the token)")
	}
	if e.Subject != "" && !safeSubject(e.Subject) {
		return nil, errors.New("subject may hold only letters, digits and . _ @ -")
	}
	g := &Grant{Name: e.Name, Streams: new(atomic.Int64), MaxSubscriptions: e.MaxSubscriptions}
	copy(g.hash[:], raw)
	if len(e.Ops) == 0 {
		return nil, errors.New("ops is required (read, write, publish, subscribe)")
	}
	for _, o := range e.Ops {
		op, ok := opNames[o]
		if !ok {
			return nil, fmt.Errorf("unknown op %q", o)
		}
		g.Ops |= op
	}
	if g.KeyPrefix, err = expand(e.KeyPrefix, e); err != nil {
		return nil, fmt.Errorf("key_prefix: %w", err)
	}
	if g.ChannelPrefix, err = expand(e.ChannelPrefix, e); err != nil {
		return nil, fmt.Errorf("channel_prefix: %w", err)
	}
	// An empty prefix would give the whole keyspace; it must be explicit.
	if g.Ops&(OpRead|OpWrite) != 0 && g.KeyPrefix == "" {
		return nil, errors.New("key_prefix is required for read and write")
	}
	if g.Ops&(OpPublish|OpSubscribe) != 0 && g.ChannelPrefix == "" {
		return nil, errors.New("channel_prefix is required for publish and subscribe")
	}
	if e.Rate < 0 || e.Burst < 0 || e.MaxSubscriptions < 0 {
		return nil, errors.New("rate, burst and max_subscriptions must not be negative")
	}
	rate := e.Rate
	if rate == 0 {
		rate = 20
	}
	burst := e.Burst
	if burst == 0 {
		burst = max(1, int(2*rate))
	}
	g.limiter = NewBucket(rate, burst)
	if g.MaxSubscriptions == 0 {
		g.MaxSubscriptions = 4
	}
	if e.UpstreamUser != "" {
		pw, err := upstreamPassword(e)
		if err != nil {
			return nil, err
		}
		g.Upstream = &upstream.Credentials{User: e.UpstreamUser, Password: pw}
	} else if e.UpstreamPasswordFile != "" || e.UpstreamPasswordEnv != "" {
		return nil, errors.New("upstream password given without upstream_user")
	}
	return g, nil
}

// upstreamPassword reads the entry's upstream password from its file or
// environment variable. The value is never logged.
func upstreamPassword(e Entry) (string, error) {
	switch {
	case e.UpstreamPasswordFile != "" && e.UpstreamPasswordEnv != "":
		return "", errors.New("set only one of upstream_password_file and upstream_password_env")
	case e.UpstreamPasswordFile != "":
		return ReadSecretFile(e.UpstreamPasswordFile)
	case e.UpstreamPasswordEnv != "":
		v := os.Getenv(e.UpstreamPasswordEnv)
		if v == "" {
			return "", fmt.Errorf("environment variable %s is empty or unset", e.UpstreamPasswordEnv)
		}
		return v, nil
	}
	return "", errors.New("upstream_user needs upstream_password_file or upstream_password_env")
}

// ReadSecretFile reads a password file: at most 4 KiB, trailing newlines
// trimmed, not empty. Errors name the file, never its content.
func ReadSecretFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("secret file: %w", err)
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return "", fmt.Errorf("secret file %s: %w", path, err)
	}
	if len(buf) > 4096 {
		return "", fmt.Errorf("secret file %s: larger than 4 KiB", path)
	}
	v := strings.TrimRight(string(buf), "\r\n")
	if v == "" {
		return "", fmt.Errorf("secret file %s: empty", path)
	}
	return v, nil
}

// expand replaces {sub} and {name} in a prefix template.
func expand(tmpl string, e Entry) (string, error) {
	if strings.Contains(tmpl, "{sub}") && e.Subject == "" {
		return "", errors.New("uses {sub} but the token has no subject")
	}
	out := strings.NewReplacer("{sub}", e.Subject, "{name}", e.Name).Replace(tmpl)
	if !safeText(out) {
		return "", errors.New("must be printable text")
	}
	return out, nil
}

// safeText reports whether s is valid UTF-8 without control characters.
func safeText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// safeSubject reports whether s holds only letters, digits and . _ @ -.
func safeSubject(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '@', r == '-':
		default:
			return false
		}
	}
	return len(s) <= 128
}

// NewToken returns a random bearer token (32 bytes, base64url) and its hex
// SHA-256 for the token file.
func NewToken() (token, hash string) {
	var raw [32]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never fails
	token = "dcg_" + base64.RawURLEncoding.EncodeToString(raw[:])
	return token, HashToken(token)
}

// HashToken returns the hex SHA-256 of token.
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
