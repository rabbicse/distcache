// Catalogue entries for the stream and geo commands. Stream demos use fixed
// entry ids so replies are the same on every run, and the consumer-group
// commands share one story: a "workers" group where alice has read two
// entries and not yet acknowledged them. Geo demos use five cities of
// Bangladesh and the map view. Blocking reads use BLOCK 100 on data that is
// already there, so they return at once.

package web

// streamSetup builds a stream of three sensor readings with fixed ids.
var streamSetup = []string{
	"XADD $s 1-1 sensor temp reading 21",
	"XADD $s 2-1 sensor temp reading 22",
	"XADD $s 3-1 sensor temp reading 23",
}

// groupSetup adds a consumer group to the stream and lets alice read two
// entries, leaving them pending.
var groupSetup = append(append([]string{}, streamSetup...),
	"XGROUP CREATE $s workers 0",
	"XREADGROUP GROUP workers alice COUNT 2 STREAMS $s >")

// citiesSetup places five cities of Bangladesh on a geo key.
const citiesSetup = "GEOADD $cities 90.4125 23.8103 Dhaka 91.7832 22.3569 Chittagong 91.8687 24.8949 Sylhet 89.5403 22.8456 Khulna 88.6042 24.3745 Rajshahi"

// geoExample builds a demo example that uses the map view.
func geoExample(title string, changes bool, watch, setup []string, steps ...string) opExample {
	ex := demoExample(title, changes, watch, setup, steps...)
	ex.View = "geo"
	return ex
}

func init() {
	const stream, geo = "stream", "geo"
	registerOps(
		// Streams.
		demoEntry("XADD", stream, "Append an entry to a stream and return its id", "XADD key [NOMKSTREAM] [KEEPREF | DELREF | ACKED] [MAXLEN | MINID [= | ~] threshold [LIMIT count]] *|id field value [field value ...]",
			demoExample("The * id lets the server pick one", true, strs("$s"), nil, "XADD $s * sensor temp reading 21"),
			demoExample("MAXLEN ~ keeps the stream near a size", true, strs("$s"), streamSetup, "XADD $s MAXLEN ~ 2 4-1 sensor temp reading 24")),
		demoEntry("XLEN", stream, "Return the number of entries in a stream", "XLEN key",
			demoExample("Count the entries", false, strs("$s"), streamSetup, "XLEN $s")),
		demoEntry("XRANGE", stream, "Return the entries between two ids, oldest first", "XRANGE key start end [COUNT count]",
			demoExample("Every entry", false, strs("$s"), streamSetup, "XRANGE $s - +"),
			demoExample("COUNT limits the reply", false, strs("$s"), streamSetup, "XRANGE $s - + COUNT 2")),
		demoEntry("XREVRANGE", stream, "Return the entries between two ids, newest first", "XREVRANGE key end start [COUNT count]",
			demoExample("The newest two entries", false, strs("$s"), streamSetup, "XREVRANGE $s + - COUNT 2")),
		demoEntry("XDEL", stream, "Remove entries by id", "XDEL key id [id ...]",
			demoExample("Delete the middle entry", true, strs("$s"), streamSetup, "XDEL $s 2-1")),
		demoEntry("XDELEX", stream, "Remove entries by id, choosing what happens to consumer groups still referencing them", "XDELEX key [KEEPREF | DELREF | ACKED] IDS numids id [id ...]",
			demoExample("Delete two entries; -1 marks an id that is not there", true, strs("$s"), streamSetup, "XDELEX $s IDS 2 2-1 9-1"),
			demoExample("ACKED keeps an entry alice has not acknowledged (2)", false, strs("$s"), groupSetup, "XDELEX $s ACKED IDS 1 1-1", "XRANGE $s - +"),
			demoExample("DELREF also drops it from the pending list", true, strs("$s"), groupSetup, "XDELEX $s DELREF IDS 1 1-1", "XPENDING $s workers")),
		demoEntry("XTRIM", stream, "Trim a stream to a maximum length or minimum id", "XTRIM key MAXLEN | MINID [= | ~] threshold [LIMIT count] [KEEPREF | DELREF | ACKED]",
			demoExample("Keep the newest two entries", true, strs("$s"), streamSetup, "XTRIM $s MAXLEN 2"),
			demoExample("MINID drops the older entries", true, strs("$s"), streamSetup, "XTRIM $s MINID 3-1"),
			demoExample("ACKED trims only what every group has acknowledged", true, strs("$s"), groupSetup, "XACK $s workers 1-1", "XTRIM $s MAXLEN 0 ACKED", "XRANGE $s - +")),
		demoEntry("XSETID", stream, "Set the last generated id of a stream", "XSETID key last-id [ENTRIESADDED entries-added] [MAXDELETEDID max-deleted-id]",
			demoExample("Move the last id forward", false, strs("$s"), streamSetup, "XSETID $s 9-0", "XINFO STREAM $s")),
		demoEntry("XREAD", stream, "Read entries newer than an id from one or more streams", "XREAD [COUNT count] [BLOCK milliseconds] STREAMS key [key ...] id [id ...]",
			demoExample("Read everything after id 1-1", false, strs("$s"), streamSetup, "XREAD COUNT 2 STREAMS $s 1-1"),
			demoExample("BLOCK waits for data; here it is already there", false, strs("$s"), streamSetup, "XREAD BLOCK 100 STREAMS $s 0")),
		demoEntry("XGROUP", stream, "Create, change or delete consumer groups and consumers", "XGROUP CREATE key group id|$ [MKSTREAM] | SETID key group id|$ | CREATECONSUMER key group consumer | DELCONSUMER key group consumer | DESTROY key group",
			demoExample("Create a group that starts at the beginning", true, strs("$s"), streamSetup, "XGROUP CREATE $s workers 0"),
			demoExample("Add a consumer to a group", true, strs("$s"), append(append([]string{}, streamSetup...), "XGROUP CREATE $s workers 0"), "XGROUP CREATECONSUMER $s workers bob"),
			demoExample("Destroy a group", true, strs("$s"), append(append([]string{}, streamSetup...), "XGROUP CREATE $s workers 0"), "XGROUP DESTROY $s workers")),
		demoEntry("XREADGROUP", stream, "Read entries as a consumer of a group; they stay pending until acknowledged", "XREADGROUP GROUP group consumer [COUNT count] [BLOCK milliseconds] [CLAIM min-idle-time] [NOACK] STREAMS key [key ...] id [id ...]",
			demoExample("Alice reads two new entries", true, strs("$s"), append(append([]string{}, streamSetup...), "XGROUP CREATE $s workers 0"), "XREADGROUP GROUP workers alice COUNT 2 STREAMS $s >"),
			demoExample("BLOCK waits for data; here it is already there", true, strs("$s"), append(append([]string{}, streamSetup...), "XGROUP CREATE $s workers 0"), "XREADGROUP GROUP workers alice BLOCK 100 STREAMS $s >")),
		demoEntry("XACK", stream, "Acknowledge entries so they leave the pending list", "XACK key group id [id ...]",
			demoExample("Alice finishes the first entry", true, strs("$s"), groupSetup, "XACK $s workers 1-1", "XPENDING $s workers")),
		demoEntry("XACKDEL", stream, "Acknowledge entries and delete them from the stream in one step", "XACKDEL key group [KEEPREF | DELREF | ACKED] IDS numids id [id ...]",
			demoExample("Alice finishes the first entry and it is deleted", true, strs("$s"), groupSetup, "XACKDEL $s workers IDS 1 1-1", "XRANGE $s - +"),
			demoExample("ACKED keeps an entry another group has not read (2)", true, strs("$s"), append(append([]string{}, groupSetup...), "XGROUP CREATE $s audit 0"), "XACKDEL $s workers ACKED IDS 1 1-1", "XRANGE $s - +")),
		demoEntry("XPENDING", stream, "Show the entries a group has delivered but not acknowledged", "XPENDING key group [[IDLE min-idle-time] start end count [consumer]]",
			demoExample("Summary of the pending list", false, strs("$s"), groupSetup, "XPENDING $s workers"),
			demoExample("The pending entries in detail", false, strs("$s"), groupSetup, "XPENDING $s workers - + 10")),
		demoEntry("XCLAIM", stream, "Take over pending entries from another consumer", "XCLAIM key group consumer min-idle-time id [id ...] [IDLE ms] [TIME ms] [RETRYCOUNT count] [FORCE] [JUSTID]",
			demoExample("Bob takes alice's entry", true, strs("$s"), groupSetup, "XCLAIM $s workers bob 0 1-1", "XPENDING $s workers - + 10")),
		demoEntry("XAUTOCLAIM", stream, "Claim pending entries that have been idle too long", "XAUTOCLAIM key group consumer min-idle-time start [COUNT count] [JUSTID]",
			demoExample("Bob takes everything alice left pending", true, strs("$s"), groupSetup, "XAUTOCLAIM $s workers bob 0 0", "XPENDING $s workers")),
		demoEntry("XINFO", stream, "Show the state of a stream, its groups and consumers", "XINFO STREAM key [FULL [COUNT count]] | GROUPS key | CONSUMERS key group",
			demoExample("Stream details", false, strs("$s"), groupSetup, "XINFO STREAM $s"),
			demoExample("The groups of a stream", false, strs("$s"), groupSetup, "XINFO GROUPS $s"),
			demoExample("The consumers of a group", false, strs("$s"), groupSetup, "XINFO CONSUMERS $s workers")),

		// Geo.
		demoEntry("GEOADD", geo, "Add places with a longitude and latitude to a geo index", "GEOADD key [NX | XX] [CH] longitude latitude member [longitude latitude member ...]",
			geoExample("Place five cities of Bangladesh", true, strs("$cities"), nil, "GEOADD $cities 90.4125 23.8103 Dhaka 91.7832 22.3569 Chittagong 91.8687 24.8949 Sylhet 89.5403 22.8456 Khulna 88.6042 24.3745 Rajshahi"),
			geoExample("XX only moves places that exist; CH counts the change", true, strs("$cities"), strs(citiesSetup), "GEOADD $cities XX CH 90.5 23.9 Dhaka 90.0 24.0 Mymensingh")),
		demoEntry("GEOPOS", geo, "Return the longitude and latitude of places", "GEOPOS key [member [member ...]]",
			geoExample("Dhaka and a place that is not there", false, strs("$cities"), strs(citiesSetup), "GEOPOS $cities Dhaka Barisal")),
		demoEntry("GEODIST", geo, "Return the distance between two places", "GEODIST key member1 member2 [M | KM | FT | MI]",
			geoExample("Dhaka to Chittagong in kilometres", false, strs("$cities"), strs(citiesSetup), "GEODIST $cities Dhaka Chittagong km")),
		demoEntry("GEOHASH", geo, "Return the geohash strings of places", "GEOHASH key [member [member ...]]",
			geoExample("Geohashes of two cities", false, strs("$cities"), strs(citiesSetup), "GEOHASH $cities Dhaka Sylhet")),
		demoEntry("GEOSEARCH", geo, "Find the places inside a circle or a box", "GEOSEARCH key FROMMEMBER member | FROMLONLAT longitude latitude BYRADIUS radius unit | BYBOX width height unit [ASC | DESC] [COUNT count [ANY]] [WITHCOORD] [WITHDIST] [WITHHASH]",
			geoExample("Cities within 300 km of Dhaka", false, strs("$cities"), strs(citiesSetup), "GEOSEARCH $cities FROMMEMBER Dhaka BYRADIUS 300 km ASC WITHDIST"),
			geoExample("Cities inside a 400 by 300 km box", false, strs("$cities"), strs(citiesSetup), "GEOSEARCH $cities FROMLONLAT 90.4 23.8 BYBOX 400 300 km ASC")),
		demoEntry("GEOSEARCHSTORE", geo, "Store the places found by a geo search in a destination key", "GEOSEARCHSTORE destination source FROMMEMBER member | FROMLONLAT longitude latitude BYRADIUS radius unit | BYBOX width height unit [ASC | DESC] [COUNT count [ANY]] [STOREDIST]",
			geoExample("Keep the cities near Dhaka", true, strs("$cities", "$near"), strs(citiesSetup), "GEOSEARCHSTORE $near $cities FROMMEMBER Dhaka BYRADIUS 300 km"),
			geoExample("STOREDIST stores distances as scores", true, strs("$cities", "$near"), strs(citiesSetup), "GEOSEARCHSTORE $near $cities FROMMEMBER Dhaka BYRADIUS 300 km STOREDIST")),
		demoEntry("GEORADIUS", geo, "Find the places within a radius of a point (use GEOSEARCH in new code)", "GEORADIUS key longitude latitude radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC] [STORE key | STOREDIST key]",
			geoExample("Cities within 250 km of a point near Dhaka", false, strs("$cities"), strs(citiesSetup), "GEORADIUS $cities 90.4 23.8 250 km WITHDIST ASC"),
			geoExample("STORE saves the result in another key", true, strs("$cities", "$near"), strs(citiesSetup), "GEORADIUS $cities 90.4 23.8 250 km STORE $near")),
		demoEntry("GEORADIUS_RO", geo, "Read-only GEORADIUS that cannot store its result", "GEORADIUS_RO key longitude latitude radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC]",
			geoExample("Cities within 250 km of a point near Dhaka", false, strs("$cities"), strs(citiesSetup), "GEORADIUS_RO $cities 90.4 23.8 250 km WITHDIST ASC")),
		demoEntry("GEORADIUSBYMEMBER", geo, "Find the places within a radius of a member (use GEOSEARCH in new code)", "GEORADIUSBYMEMBER key member radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC] [STORE key | STOREDIST key]",
			geoExample("Cities within 200 km of Sylhet", false, strs("$cities"), strs(citiesSetup), "GEORADIUSBYMEMBER $cities Sylhet 200 km WITHDIST ASC"),
			geoExample("STOREDIST saves the distances in another key", true, strs("$cities", "$near"), strs(citiesSetup), "GEORADIUSBYMEMBER $cities Sylhet 200 km STOREDIST $near")),
		demoEntry("GEORADIUSBYMEMBER_RO", geo, "Read-only GEORADIUSBYMEMBER that cannot store its result", "GEORADIUSBYMEMBER_RO key member radius M | KM | FT | MI [WITHCOORD] [WITHDIST] [WITHHASH] [COUNT count [ANY]] [ASC | DESC]",
			geoExample("Cities within 200 km of Khulna", false, strs("$cities"), strs(citiesSetup), "GEORADIUSBYMEMBER_RO $cities Khulna 200 km WITHDIST ASC")),
	)
}
