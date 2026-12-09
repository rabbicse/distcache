// Package acl implements Redis 8.4 access control lists (acl.c): users with
// passwords, command, key and channel permissions grouped in selectors, the
// rule language of ACL SETUSER and the aclfile, the ACL log, and the
// permission checks the dispatcher runs before a command executes.
//
// The package has no dependency on the server. The server builds a Table
// from its command table (each command and subcommand gets a dense ID and the
// ACL categories Redis 8.4 assigns it), then creates users against it. Users
// are immutable once built: ACL SETUSER clones a user, applies the rules and
// publishes the clone, so a connection can keep a pointer to the user it
// authenticated as and check permissions without locking.
package acl

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
)

// Command categories, with Redis's bit values (ACL_CATEGORY_*).
const (
	CatKeyspace uint64 = 1 << iota
	CatRead
	CatWrite
	CatSet
	CatSortedSet
	CatList
	CatHash
	CatString
	CatBitmap
	CatHyperLogLog
	CatGeo
	CatStream
	CatPubSub
	CatAdmin
	CatFast
	CatSlow
	CatBlocking
	CatDangerous
	CatConnection
	CatTransaction
	CatScripting
)

// Category is one ACL command category.
type Category struct {
	Name string
	Bit  uint64
}

// Categories lists the categories in Redis's order, which is the order of
// ACL CAT and of the categories in COMMAND INFO.
var Categories = []Category{
	{"keyspace", CatKeyspace}, {"read", CatRead}, {"write", CatWrite}, {"set", CatSet},
	{"sortedset", CatSortedSet}, {"list", CatList}, {"hash", CatHash}, {"string", CatString},
	{"bitmap", CatBitmap}, {"hyperloglog", CatHyperLogLog}, {"geo", CatGeo}, {"stream", CatStream},
	{"pubsub", CatPubSub}, {"admin", CatAdmin}, {"fast", CatFast}, {"slow", CatSlow},
	{"blocking", CatBlocking}, {"dangerous", CatDangerous}, {"connection", CatConnection},
	{"transaction", CatTransaction}, {"scripting", CatScripting},
}

// AddCategory adds a module ACL category (RedisModule_AddACLCategory) after
// the existing ones and returns its bit; a name that already exists returns
// that category's bit. It must run before any Table or user is built, from an
// init function, as Redis allows it only while a module loads. It panics when
// all 64 bits are taken or the name is empty or has a space.
func AddCategory(name string) uint64 {
	name = strings.ToLower(name)
	if name == "" || HasSpaces(name) {
		panic("acl: bad category name " + strconv.Quote(name))
	}
	if bit := CategoryByName(name); bit != 0 {
		return bit
	}
	if len(Categories) >= 64 {
		panic("acl: too many categories")
	}
	bit := uint64(1) << len(Categories)
	Categories = append(Categories, Category{name, bit})
	return bit
}

// CategoryByName returns the bit of a category name (case-insensitive), or 0
// when there is no such category.
func CategoryByName(name string) uint64 {
	for _, c := range Categories {
		if strings.EqualFold(c.Name, name) {
			return c.Bit
		}
	}
	return 0
}

// CategoryNames returns the names of the categories set in bits, each with
// a leading "@", in Redis's order.
func CategoryNames(bits uint64) []string {
	var out []string
	for _, c := range Categories {
		if bits&c.Bit != 0 {
			out = append(out, "@"+c.Name)
		}
	}
	return out
}

// Result is the outcome of a permission check (Redis's ACL_OK and
// ACL_DENIED_*; the values order the denials as Redis does when it picks
// which one to report).
type Result int

// Check results and ACL LOG reasons.
const (
	OK Result = iota
	DeniedCmd
	DeniedKey
	DeniedAuth
	DeniedChannel
)

// Log contexts: where a denied command ran.
const (
	CtxToplevel = iota
	CtxLua
	CtxMulti
	CtxModule
)

// Key permissions of a key pattern.
const (
	PermRead  = 1 << 0
	PermWrite = 1 << 1
	PermAll   = PermRead | PermWrite
)

// hashLen is the length of a password hash: SHA-256 in lowercase hex.
const hashLen = sha256.Size * 2

// HashPassword returns the SHA-256 of a cleartext password in lowercase hex,
// the form Redis stores and shows.
func HashPassword(pw string) string {
	sum := sha256.Sum256([]byte(pw))
	return hex.EncodeToString(sum[:])
}

// validHash reports whether h is a password hash: exactly 64 lowercase
// hexadecimal characters.
func validHash(h string) bool {
	if len(h) != hashLen {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if (c < 'a' || c > 'f') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// equalHash compares two password hashes in constant time.
func equalHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Rule errors, with Redis's texts (ACLSetUserStringError).
var (
	ErrUnknownCommand      = errors.New("Unknown command or category name in ACL")
	ErrSyntax              = errors.New("Syntax error")
	ErrPatternAfterAllKeys = errors.New("Adding a pattern after the * pattern (or the 'allkeys' flag) is not valid " +
		"and does not have any effect. Try 'resetkeys' to start with an empty list of patterns")
	ErrPatternAfterAllChannels = errors.New("Adding a pattern after the * pattern (or the 'allchannels' flag) is not " +
		"valid and does not have any effect. Try 'resetchannels' to start with an empty list of channels")
	ErrNoSuchPassword = errors.New("The password you are trying to remove from the user does not exist")
	ErrBadHash        = errors.New("The password hash must be exactly 64 characters and contain only lowercase " +
		"hexadecimal characters")
	ErrDuplicateUser = errors.New("Duplicate user found. A user can only be defined once in config files")
	ErrFirstArgOfSub = errors.New("Allowing first-arg of a subcommand is not supported")
)

// HasSpaces reports whether s contains a space or NUL character, which Redis
// refuses in usernames and patterns (ACLStringHasSpaces).
func HasSpaces(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\v', '\f', '\r', 0:
			return true
		}
	}
	return false
}
