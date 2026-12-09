// Code generated from Redis 8.4.0 src/commands.def; DO NOT EDIT.

package acl

// redisCatalog holds, for every Redis 8.4 command and subcommand, its arity,
// ACL categories (explicit plus those implied by its flags, as
// setImplicitACLCategories does), key specs and key extraction procedure.
var redisCatalog = map[string]*CatalogEntry{
	"acl": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"cat": {
				Arity:      -2,
				Categories: CatSlow,
			},
			"deluser": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"dryrun": {
				Arity:      -4,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"genpass": {
				Arity:      -2,
				Categories: CatSlow,
			},
			"getuser": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"list": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"load": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"log": {
				Arity:      -2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"save": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"setuser": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"users": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"whoami": {
				Arity:      2,
				Categories: CatSlow,
			},
		},
	},
	"append": {
		Arity:      3,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"asking": {
		Arity:      1,
		Categories: CatFast | CatConnection,
	},
	"auth": {
		Arity:      -2,
		Categories: CatFast | CatConnection,
		NoAuth:     true,
	},
	"bgrewriteaof": {
		Arity:      1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"bgsave": {
		Arity:      -1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"bitcount": {
		Arity:      -2,
		Categories: CatRead | CatBitmap | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"bitfield": {
		Arity:      -2,
		Categories: CatWrite | CatBitmap | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate | KeyAccess | KeyVariableFlags, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
		GetKeys: "bitfield",
	},
	"bitfield_ro": {
		Arity:      -2,
		Categories: CatRead | CatBitmap | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"bitop": {
		Arity:      -4,
		Categories: CatWrite | CatBitmap | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 3, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"bitpos": {
		Arity:      -3,
		Categories: CatRead | CatBitmap | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"blmove": {
		Arity:      6,
		Categories: CatWrite | CatList | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"blmpop": {
		Arity:      -5,
		Categories: CatWrite | CatList | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"blpop": {
		Arity:      -3,
		Categories: CatWrite | CatList | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: -2, KeyStep: 1, Limit: 0},
		},
	},
	"brpop": {
		Arity:      -3,
		Categories: CatWrite | CatList | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: -2, KeyStep: 1, Limit: 0},
		},
	},
	"brpoplpush": {
		Arity:      4,
		Categories: CatWrite | CatList | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"bzmpop": {
		Arity:      -5,
		Categories: CatWrite | CatSortedSet | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"bzpopmax": {
		Arity:      -3,
		Categories: CatWrite | CatSortedSet | CatFast | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: -2, KeyStep: 1, Limit: 0},
		},
	},
	"bzpopmin": {
		Arity:      -3,
		Categories: CatWrite | CatSortedSet | CatFast | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: -2, KeyStep: 1, Limit: 0},
		},
	},
	"client": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"caching": {
				Arity:      3,
				Categories: CatSlow | CatConnection,
			},
			"getname": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"getredir": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"id": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"info": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"kill": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous | CatConnection,
			},
			"list": {
				Arity:      -2,
				Categories: CatAdmin | CatSlow | CatDangerous | CatConnection,
			},
			"no-evict": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous | CatConnection,
			},
			"no-touch": {
				Arity:      3,
				Categories: CatSlow | CatConnection,
			},
			"pause": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous | CatConnection,
			},
			"reply": {
				Arity:      3,
				Categories: CatSlow | CatConnection,
			},
			"setinfo": {
				Arity:      4,
				Categories: CatSlow | CatConnection,
			},
			"setname": {
				Arity:      3,
				Categories: CatSlow | CatConnection,
			},
			"tracking": {
				Arity:      -3,
				Categories: CatSlow | CatConnection,
			},
			"trackinginfo": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"unblock": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous | CatConnection,
			},
			"unpause": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous | CatConnection,
			},
		},
	},
	"cluster": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"addslots": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"addslotsrange": {
				Arity:      -4,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"bumpepoch": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"count-failure-reports": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"countkeysinslot": {
				Arity:      3,
				Categories: CatSlow,
			},
			"delslots": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"delslotsrange": {
				Arity:      -4,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"failover": {
				Arity:      -2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"flushslots": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"forget": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"getkeysinslot": {
				Arity:      4,
				Categories: CatSlow,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"info": {
				Arity:      2,
				Categories: CatSlow,
			},
			"keyslot": {
				Arity:      3,
				Categories: CatSlow,
			},
			"links": {
				Arity:      2,
				Categories: CatSlow,
			},
			"meet": {
				Arity:      -4,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"migration": {
				Arity:      -4,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"myid": {
				Arity:      2,
				Categories: CatSlow,
			},
			"myshardid": {
				Arity:      2,
				Categories: CatSlow,
			},
			"nodes": {
				Arity:      2,
				Categories: CatSlow,
			},
			"replicas": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"replicate": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"reset": {
				Arity:      -2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"saveconfig": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"set-config-epoch": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"setslot": {
				Arity:      -4,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"shards": {
				Arity:      2,
				Categories: CatSlow,
			},
			"slaves": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"slot-stats": {
				Arity:      -4,
				Categories: CatSlow,
			},
			"slots": {
				Arity:      2,
				Categories: CatSlow,
			},
			"syncslots": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
		},
	},
	"command": {
		Arity:      -1,
		Categories: CatSlow | CatConnection,
		Subcommands: map[string]*CatalogEntry{
			"count": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"docs": {
				Arity:      -2,
				Categories: CatSlow | CatConnection,
			},
			"getkeys": {
				Arity:      -3,
				Categories: CatSlow | CatConnection,
			},
			"getkeysandflags": {
				Arity:      -3,
				Categories: CatSlow | CatConnection,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow | CatConnection,
			},
			"info": {
				Arity:      -2,
				Categories: CatSlow | CatConnection,
			},
			"list": {
				Arity:      -2,
				Categories: CatSlow | CatConnection,
			},
		},
	},
	"config": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"get": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"resetstat": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"rewrite": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"set": {
				Arity:      -4,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
		},
	},
	"copy": {
		Arity:      -3,
		Categories: CatKeyspace | CatWrite | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyOW | KeyUpdate, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"dbsize": {
		Arity:      1,
		Categories: CatKeyspace | CatRead | CatFast,
	},
	"debug": {
		Arity:      -2,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"decr": {
		Arity:      2,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"decrby": {
		Arity:      3,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"del": {
		Arity:      -2,
		Categories: CatKeyspace | CatWrite | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRM | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"delex": {
		Arity:      -2,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete | KeyVariableFlags, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
		GetKeys: "delex",
	},
	"digest": {
		Arity:      2,
		Categories: CatRead | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"discard": {
		Arity:      1,
		Categories: CatFast | CatTransaction,
	},
	"dump": {
		Arity:      2,
		Categories: CatKeyspace | CatRead | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"echo": {
		Arity:      2,
		Categories: CatFast | CatConnection,
	},
	"eval": {
		Arity:      -3,
		Categories: CatSlow | CatScripting,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"eval_ro": {
		Arity:      -3,
		Categories: CatSlow | CatScripting,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"evalsha": {
		Arity:      -3,
		Categories: CatSlow | CatScripting,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"evalsha_ro": {
		Arity:      -3,
		Categories: CatSlow | CatScripting,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"exec": {
		Arity:      1,
		Categories: CatSlow | CatTransaction,
	},
	"exists": {
		Arity:      -2,
		Categories: CatKeyspace | CatRead | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"expire": {
		Arity:      -3,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"expireat": {
		Arity:      -3,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"expiretime": {
		Arity:      2,
		Categories: CatKeyspace | CatRead | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"failover": {
		Arity:      -1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"fcall": {
		Arity:      -3,
		Categories: CatSlow | CatScripting,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"fcall_ro": {
		Arity:      -3,
		Categories: CatSlow | CatScripting,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"flushall": {
		Arity:      -1,
		Categories: CatKeyspace | CatWrite | CatSlow | CatDangerous,
	},
	"flushdb": {
		Arity:      -1,
		Categories: CatKeyspace | CatWrite | CatSlow | CatDangerous,
	},
	"function": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"delete": {
				Arity:      3,
				Categories: CatWrite | CatSlow | CatScripting,
			},
			"dump": {
				Arity:      2,
				Categories: CatSlow | CatScripting,
			},
			"flush": {
				Arity:      -2,
				Categories: CatWrite | CatSlow | CatScripting,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow | CatScripting,
			},
			"kill": {
				Arity:      2,
				Categories: CatSlow | CatScripting,
			},
			"list": {
				Arity:      -2,
				Categories: CatSlow | CatScripting,
			},
			"load": {
				Arity:      -3,
				Categories: CatWrite | CatSlow | CatScripting,
			},
			"restore": {
				Arity:      -3,
				Categories: CatWrite | CatSlow | CatScripting,
			},
			"stats": {
				Arity:      2,
				Categories: CatSlow | CatScripting,
			},
		},
	},
	"geoadd": {
		Arity:      -5,
		Categories: CatWrite | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"geodist": {
		Arity:      -4,
		Categories: CatRead | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"geohash": {
		Arity:      -2,
		Categories: CatRead | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"geopos": {
		Arity:      -2,
		Categories: CatRead | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"georadius": {
		Arity:      -6,
		Categories: CatWrite | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyOW | KeyUpdate, BeginKeyword: "STORE", KeywordFrom: 6, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyOW | KeyUpdate, BeginKeyword: "STOREDIST", KeywordFrom: 6, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
		GetKeys: "generic",
	},
	"georadius_ro": {
		Arity:      -6,
		Categories: CatRead | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"georadiusbymember": {
		Arity:      -5,
		Categories: CatWrite | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyOW | KeyUpdate, BeginKeyword: "STORE", KeywordFrom: 5, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyOW | KeyUpdate, BeginKeyword: "STOREDIST", KeywordFrom: 5, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
		GetKeys: "generic",
	},
	"georadiusbymember_ro": {
		Arity:      -5,
		Categories: CatRead | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"geosearch": {
		Arity:      -7,
		Categories: CatRead | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"geosearchstore": {
		Arity:      -8,
		Categories: CatWrite | CatGeo | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"get": {
		Arity:      2,
		Categories: CatRead | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"getbit": {
		Arity:      3,
		Categories: CatRead | CatBitmap | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"getdel": {
		Arity:      2,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"getex": {
		Arity:      -2,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"getrange": {
		Arity:      4,
		Categories: CatRead | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"getset": {
		Arity:      3,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hdel": {
		Arity:      -3,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hello": {
		Arity:      -1,
		Categories: CatFast | CatConnection,
		NoAuth:     true,
	},
	"hexists": {
		Arity:      3,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hexpire": {
		Arity:      -6,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hexpireat": {
		Arity:      -6,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hexpiretime": {
		Arity:      -5,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hget": {
		Arity:      3,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hgetall": {
		Arity:      2,
		Categories: CatRead | CatHash | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hgetdel": {
		Arity:      -5,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hgetex": {
		Arity:      -5,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hincrby": {
		Arity:      4,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hincrbyfloat": {
		Arity:      4,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hkeys": {
		Arity:      2,
		Categories: CatRead | CatHash | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hlen": {
		Arity:      2,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hmget": {
		Arity:      -3,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hmset": {
		Arity:      -4,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hpersist": {
		Arity:      -5,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hpexpire": {
		Arity:      -6,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hpexpireat": {
		Arity:      -6,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hpexpiretime": {
		Arity:      -5,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hpttl": {
		Arity:      -5,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hrandfield": {
		Arity:      -2,
		Categories: CatRead | CatHash | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hscan": {
		Arity:      -3,
		Categories: CatRead | CatHash | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hset": {
		Arity:      -4,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hsetex": {
		Arity:      -6,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hsetnx": {
		Arity:      4,
		Categories: CatWrite | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hstrlen": {
		Arity:      3,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"httl": {
		Arity:      -5,
		Categories: CatRead | CatHash | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"hvals": {
		Arity:      2,
		Categories: CatRead | CatHash | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"incr": {
		Arity:      2,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"incrby": {
		Arity:      3,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"incrbyfloat": {
		Arity:      3,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"info": {
		Arity:      -1,
		Categories: CatSlow | CatDangerous,
	},
	"keys": {
		Arity:      2,
		Categories: CatKeyspace | CatRead | CatSlow | CatDangerous,
	},
	"lastsave": {
		Arity:      1,
		Categories: CatAdmin | CatFast | CatDangerous,
	},
	"latency": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"doctor": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"graph": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"histogram": {
				Arity:      -2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"history": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"latest": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"reset": {
				Arity:      -2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
		},
	},
	"lcs": {
		Arity:      -3,
		Categories: CatRead | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 1, KeyStep: 1, Limit: 0},
		},
	},
	"lindex": {
		Arity:      3,
		Categories: CatRead | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"linsert": {
		Arity:      5,
		Categories: CatWrite | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"llen": {
		Arity:      2,
		Categories: CatRead | CatList | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lmove": {
		Arity:      5,
		Categories: CatWrite | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lmpop": {
		Arity:      -4,
		Categories: CatWrite | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"lolwut": {
		Arity:      -1,
		Categories: CatRead | CatFast,
	},
	"lpop": {
		Arity:      -2,
		Categories: CatWrite | CatList | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lpos": {
		Arity:      -3,
		Categories: CatRead | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lpush": {
		Arity:      -3,
		Categories: CatWrite | CatList | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lpushx": {
		Arity:      -3,
		Categories: CatWrite | CatList | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lrange": {
		Arity:      4,
		Categories: CatRead | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lrem": {
		Arity:      4,
		Categories: CatWrite | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"lset": {
		Arity:      4,
		Categories: CatWrite | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"ltrim": {
		Arity:      4,
		Categories: CatWrite | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"memory": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"doctor": {
				Arity:      2,
				Categories: CatSlow,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"malloc-stats": {
				Arity:      2,
				Categories: CatSlow,
			},
			"purge": {
				Arity:      2,
				Categories: CatSlow,
			},
			"stats": {
				Arity:      2,
				Categories: CatSlow,
			},
			"usage": {
				Arity:      -3,
				Categories: CatRead | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
		},
	},
	"mget": {
		Arity:      -2,
		Categories: CatRead | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"migrate": {
		Arity:      -6,
		Categories: CatKeyspace | CatWrite | CatSlow | CatDangerous,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 3, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRW | KeyAccess | KeyDelete | KeyIncomplete, BeginKeyword: "KEYS", KeywordFrom: -2, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
		GetKeys: "migrate",
	},
	"module": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"list": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"load": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"loadex": {
				Arity:      -3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"unload": {
				Arity:      3,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
		},
	},
	"monitor": {
		Arity:      1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"move": {
		Arity:      3,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"mset": {
		Arity:      -3,
		Categories: CatWrite | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 2, Limit: 0},
		},
	},
	"msetex": {
		Arity:      -4,
		Categories: CatWrite | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 2},
		},
	},
	"msetnx": {
		Arity:      -3,
		Categories: CatWrite | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 2, Limit: 0},
		},
	},
	"multi": {
		Arity:      1,
		Categories: CatFast | CatTransaction,
	},
	"object": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"encoding": {
				Arity:      3,
				Categories: CatKeyspace | CatRead | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"freq": {
				Arity:      3,
				Categories: CatKeyspace | CatRead | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"help": {
				Arity:      2,
				Categories: CatKeyspace | CatSlow,
			},
			"idletime": {
				Arity:      3,
				Categories: CatKeyspace | CatRead | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"refcount": {
				Arity:      3,
				Categories: CatKeyspace | CatRead | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
		},
	},
	"persist": {
		Arity:      2,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"pexpire": {
		Arity:      -3,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"pexpireat": {
		Arity:      -3,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"pexpiretime": {
		Arity:      2,
		Categories: CatKeyspace | CatRead | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"pfadd": {
		Arity:      -2,
		Categories: CatWrite | CatHyperLogLog | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"pfcount": {
		Arity:      -2,
		Categories: CatRead | CatHyperLogLog | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"pfdebug": {
		Arity:      3,
		Categories: CatWrite | CatHyperLogLog | CatAdmin | CatSlow | CatDangerous,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"pfmerge": {
		Arity:      -2,
		Categories: CatWrite | CatHyperLogLog | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"pfselftest": {
		Arity:      1,
		Categories: CatHyperLogLog | CatAdmin | CatSlow | CatDangerous,
	},
	"ping": {
		Arity:      -1,
		Categories: CatFast | CatConnection,
	},
	"psetex": {
		Arity:      4,
		Categories: CatWrite | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"psubscribe": {
		Arity:      -2,
		Categories: CatPubSub | CatSlow,
	},
	"psync": {
		Arity:      -3,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"pttl": {
		Arity:      2,
		Categories: CatKeyspace | CatRead | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"publish": {
		Arity:      3,
		Categories: CatPubSub | CatFast,
	},
	"pubsub": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"channels": {
				Arity:      -2,
				Categories: CatPubSub | CatSlow,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"numpat": {
				Arity:      2,
				Categories: CatPubSub | CatSlow,
			},
			"numsub": {
				Arity:      -2,
				Categories: CatPubSub | CatSlow,
			},
			"shardchannels": {
				Arity:      -2,
				Categories: CatPubSub | CatSlow,
			},
			"shardnumsub": {
				Arity:      -2,
				Categories: CatPubSub | CatSlow,
			},
		},
	},
	"punsubscribe": {
		Arity:      -1,
		Categories: CatPubSub | CatSlow,
	},
	"quit": {
		Arity:      -1,
		Categories: CatFast | CatConnection,
		NoAuth:     true,
	},
	"randomkey": {
		Arity:      1,
		Categories: CatKeyspace | CatRead | CatSlow,
	},
	"readonly": {
		Arity:      1,
		Categories: CatFast | CatConnection,
	},
	"readwrite": {
		Arity:      1,
		Categories: CatFast | CatConnection,
	},
	"rename": {
		Arity:      3,
		Categories: CatKeyspace | CatWrite | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyOW | KeyUpdate, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"renamenx": {
		Arity:      3,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyOW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"replconf": {
		Arity:      -1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"replicaof": {
		Arity:      3,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"reset": {
		Arity:      1,
		Categories: CatFast | CatConnection,
		NoAuth:     true,
	},
	"restore": {
		Arity:      -4,
		Categories: CatKeyspace | CatWrite | CatSlow | CatDangerous,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"restore-asking": {
		Arity:      -4,
		Categories: CatKeyspace | CatWrite | CatSlow | CatDangerous,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"role": {
		Arity:      1,
		Categories: CatAdmin | CatFast | CatDangerous,
	},
	"rpop": {
		Arity:      -2,
		Categories: CatWrite | CatList | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"rpoplpush": {
		Arity:      3,
		Categories: CatWrite | CatList | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"rpush": {
		Arity:      -3,
		Categories: CatWrite | CatList | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"rpushx": {
		Arity:      -3,
		Categories: CatWrite | CatList | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"sadd": {
		Arity:      -3,
		Categories: CatWrite | CatSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"save": {
		Arity:      1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"scan": {
		Arity:      -2,
		Categories: CatKeyspace | CatRead | CatSlow,
	},
	"scard": {
		Arity:      2,
		Categories: CatRead | CatSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"script": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"debug": {
				Arity:      3,
				Categories: CatSlow | CatScripting,
			},
			"exists": {
				Arity:      -3,
				Categories: CatSlow | CatScripting,
			},
			"flush": {
				Arity:      -2,
				Categories: CatSlow | CatScripting,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow | CatScripting,
			},
			"kill": {
				Arity:      2,
				Categories: CatSlow | CatScripting,
			},
			"load": {
				Arity:      3,
				Categories: CatSlow | CatScripting,
			},
		},
	},
	"sdiff": {
		Arity:      -2,
		Categories: CatRead | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"sdiffstore": {
		Arity:      -3,
		Categories: CatWrite | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"select": {
		Arity:      2,
		Categories: CatFast | CatConnection,
	},
	"set": {
		Arity:      -3,
		Categories: CatWrite | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate | KeyVariableFlags, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
		GetKeys: "set",
	},
	"setbit": {
		Arity:      4,
		Categories: CatWrite | CatBitmap | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"setex": {
		Arity:      4,
		Categories: CatWrite | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"setnx": {
		Arity:      3,
		Categories: CatWrite | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyInsert, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"setrange": {
		Arity:      4,
		Categories: CatWrite | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"shutdown": {
		Arity:      -1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"sinter": {
		Arity:      -2,
		Categories: CatRead | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"sintercard": {
		Arity:      -3,
		Categories: CatRead | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"sinterstore": {
		Arity:      -3,
		Categories: CatWrite | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"sismember": {
		Arity:      3,
		Categories: CatRead | CatSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"slaveof": {
		Arity:      3,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"slowlog": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"get": {
				Arity:      -2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"help": {
				Arity:      2,
				Categories: CatSlow,
			},
			"len": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
			"reset": {
				Arity:      2,
				Categories: CatAdmin | CatSlow | CatDangerous,
			},
		},
	},
	"smembers": {
		Arity:      2,
		Categories: CatRead | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"smismember": {
		Arity:      -3,
		Categories: CatRead | CatSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"smove": {
		Arity:      4,
		Categories: CatWrite | CatSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"sort": {
		Arity:      -2,
		Categories: CatWrite | CatSet | CatSortedSet | CatList | CatSlow | CatDangerous,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginUnknown: true, Find: FindUnknown},
			{Flags: KeyOW | KeyUpdate, BeginUnknown: true, Find: FindUnknown},
		},
		GetKeys: "sort",
	},
	"sort_ro": {
		Arity:      -2,
		Categories: CatRead | CatSet | CatSortedSet | CatList | CatSlow | CatDangerous,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginUnknown: true, Find: FindUnknown},
		},
		GetKeys: "sort_ro",
	},
	"spop": {
		Arity:      -2,
		Categories: CatWrite | CatSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"spublish": {
		Arity:      3,
		Categories: CatPubSub | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyNotKey, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"srandmember": {
		Arity:      -2,
		Categories: CatRead | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"srem": {
		Arity:      -3,
		Categories: CatWrite | CatSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"sscan": {
		Arity:      -3,
		Categories: CatRead | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"ssubscribe": {
		Arity:      -2,
		Categories: CatPubSub | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyNotKey, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"strlen": {
		Arity:      2,
		Categories: CatRead | CatString | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"subscribe": {
		Arity:      -2,
		Categories: CatPubSub | CatSlow,
	},
	"substr": {
		Arity:      4,
		Categories: CatRead | CatString | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"sunion": {
		Arity:      -2,
		Categories: CatRead | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"sunionstore": {
		Arity:      -3,
		Categories: CatWrite | CatSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"sunsubscribe": {
		Arity:      -1,
		Categories: CatPubSub | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyNotKey, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"swapdb": {
		Arity:      3,
		Categories: CatKeyspace | CatWrite | CatFast | CatDangerous,
	},
	"sync": {
		Arity:      1,
		Categories: CatAdmin | CatSlow | CatDangerous,
	},
	"time": {
		Arity:      1,
		Categories: CatFast,
	},
	"touch": {
		Arity:      -2,
		Categories: CatKeyspace | CatRead | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"trimslots": {
		Arity:      -5,
		Categories: CatKeyspace | CatWrite | CatSlow | CatDangerous,
	},
	"ttl": {
		Arity:      2,
		Categories: CatKeyspace | CatRead | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"type": {
		Arity:      2,
		Categories: CatKeyspace | CatRead | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"unlink": {
		Arity:      -2,
		Categories: CatKeyspace | CatWrite | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRM | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"unsubscribe": {
		Arity:      -1,
		Categories: CatPubSub | CatSlow,
	},
	"unwatch": {
		Arity:      1,
		Categories: CatFast | CatTransaction,
	},
	"wait": {
		Arity:      3,
		Categories: CatSlow | CatBlocking | CatConnection,
	},
	"waitaof": {
		Arity:      4,
		Categories: CatSlow | CatBlocking | CatConnection,
	},
	"watch": {
		Arity:      -2,
		Categories: CatFast | CatTransaction,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 0},
		},
	},
	"xack": {
		Arity:      -4,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xackdel": {
		Arity:      -6,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xadd": {
		Arity:      -5,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xautoclaim": {
		Arity:      -6,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xclaim": {
		Arity:      -6,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xdel": {
		Arity:      -3,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xdelex": {
		Arity:      -5,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xgroup": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"create": {
				Arity:      -5,
				Categories: CatWrite | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"createconsumer": {
				Arity:      5,
				Categories: CatWrite | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRW | KeyInsert, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"delconsumer": {
				Arity:      5,
				Categories: CatWrite | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRW | KeyDelete, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"destroy": {
				Arity:      4,
				Categories: CatWrite | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRW | KeyDelete, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"help": {
				Arity:      2,
				Categories: CatStream | CatSlow,
			},
			"setid": {
				Arity:      -5,
				Categories: CatWrite | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRW | KeyUpdate, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
		},
	},
	"xinfo": {
		Arity:      -2,
		Categories: CatSlow,
		Subcommands: map[string]*CatalogEntry{
			"consumers": {
				Arity:      4,
				Categories: CatRead | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"groups": {
				Arity:      3,
				Categories: CatRead | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
			"help": {
				Arity:      2,
				Categories: CatStream | CatSlow,
			},
			"stream": {
				Arity:      -3,
				Categories: CatRead | CatStream | CatSlow,
				KeySpecs: []KeySpec{
					{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
				},
			},
		},
	},
	"xlen": {
		Arity:      2,
		Categories: CatRead | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xpending": {
		Arity:      -3,
		Categories: CatRead | CatStream | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xrange": {
		Arity:      -4,
		Categories: CatRead | CatStream | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xread": {
		Arity:      -4,
		Categories: CatRead | CatStream | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginKeyword: "STREAMS", KeywordFrom: 1, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 2},
		},
		GetKeys: "generic",
	},
	"xreadgroup": {
		Arity:      -7,
		Categories: CatWrite | CatStream | CatSlow | CatBlocking,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginKeyword: "STREAMS", KeywordFrom: 4, Find: FindRange, LastKey: -1, KeyStep: 1, Limit: 2},
		},
		GetKeys: "generic",
	},
	"xrevrange": {
		Arity:      -4,
		Categories: CatRead | CatStream | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xsetid": {
		Arity:      -3,
		Categories: CatWrite | CatStream | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"xtrim": {
		Arity:      -4,
		Categories: CatWrite | CatStream | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zadd": {
		Arity:      -4,
		Categories: CatWrite | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zcard": {
		Arity:      2,
		Categories: CatRead | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zcount": {
		Arity:      4,
		Categories: CatRead | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zdiff": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"zdiffstore": {
		Arity:      -4,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"zincrby": {
		Arity:      4,
		Categories: CatWrite | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zinter": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"zintercard": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"zinterstore": {
		Arity:      -4,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"zlexcount": {
		Arity:      4,
		Categories: CatRead | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zmpop": {
		Arity:      -4,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"zmscore": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zpopmax": {
		Arity:      -2,
		Categories: CatWrite | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zpopmin": {
		Arity:      -2,
		Categories: CatWrite | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyAccess | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrandmember": {
		Arity:      -2,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrange": {
		Arity:      -4,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrangebylex": {
		Arity:      -4,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrangebyscore": {
		Arity:      -4,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrangestore": {
		Arity:      -5,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrank": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrem": {
		Arity:      -3,
		Categories: CatWrite | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zremrangebylex": {
		Arity:      4,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zremrangebyrank": {
		Arity:      4,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zremrangebyscore": {
		Arity:      4,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRW | KeyDelete, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrevrange": {
		Arity:      -4,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrevrangebylex": {
		Arity:      -4,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrevrangebyscore": {
		Arity:      -4,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zrevrank": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zscan": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zscore": {
		Arity:      3,
		Categories: CatRead | CatSortedSet | CatFast,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
		},
	},
	"zunion": {
		Arity:      -3,
		Categories: CatRead | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyRO | KeyAccess, BeginIndex: 1, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
	"zunionstore": {
		Arity:      -4,
		Categories: CatWrite | CatSortedSet | CatSlow,
		KeySpecs: []KeySpec{
			{Flags: KeyOW | KeyUpdate, BeginIndex: 1, Find: FindRange, LastKey: 0, KeyStep: 1, Limit: 0},
			{Flags: KeyRO | KeyAccess, BeginIndex: 2, Find: FindKeyNum, KeyNumIdx: 0, FirstKey: 1, KeyStep: 1},
		},
		GetKeys: "generic",
	},
}
