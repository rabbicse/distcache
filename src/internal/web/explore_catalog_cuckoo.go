// Catalogue entries for the cuckoo filter commands (CF.*). Every entry is a
// demo on a small filter of fruit names; the watched key is shown through
// CF.INFO, so a demo that adds or deletes items shows the counts changing.

package web

import (
	"strconv"

	"github.com/rabbicse/distcache/src/internal/ds/cuckoo"
)

// cuckooSetup reserves a small cuckoo filter.
const cuckooSetup = "CF.RESERVE $fruit 100"

// cuckooAdd adds three items to the filter cuckooSetup reserves.
const cuckooAdd = "CF.INSERT $fruit ITEMS apple banana cherry"

// cuckooDump returns CF.LOADCHUNK lines that rebuild a small filter holding
// "apple" into key: the SCANDUMP header at iterator 1, then its one chunk at
// the iterator SCANDUMP returned with it. The bytes are built here rather
// than written out, so they always match the server's format.
func cuckooDump(key string) (header, chunk string) {
	f, err := cuckoo.New(8, 2, 20, 1)
	if err != nil || f.Insert([]byte("apple")) != cuckoo.Inserted {
		panic("explore: cuckoo demo filter")
	}
	next, data := f.Chunk(1)
	header = "CF.LOADCHUNK " + key + " 1 " + quoteArg(string(f.AppendHeader(nil)))
	chunk = "CF.LOADCHUNK " + key + " " + strconv.FormatInt(next, 10) + " " + quoteArg(string(data))
	return header, chunk
}

func init() {
	const cf = "cuckoo"
	hdr, chunk := cuckooDump("$copy")
	filled := strs(cuckooSetup, cuckooAdd)
	registerOps(
		demoEntry("CF.RESERVE", cf, "Create an empty cuckoo filter with a chosen capacity", "CF.RESERVE key capacity [BUCKETSIZE bucketsize] [MAXITERATIONS maxiterations] [EXPANSION expansion]",
			demoExample("Reserve a filter for 1000 items", true, strs("$fruit"), nil, "CF.RESERVE $fruit 1000"),
			demoExample("A non-scaling filter refuses items once full", true, strs("$fruit"), nil, "CF.RESERVE $fruit 4 EXPANSION 0", "CF.INSERT $fruit ITEMS a b c d e f"),
			demoExample("Reserving an existing key is an error", false, strs("$fruit"), strs(cuckooSetup), "CF.RESERVE $fruit 100")),
		demoEntry("CF.ADD", cf, "Add an item to a cuckoo filter, creating the filter if needed", "CF.ADD key item",
			demoExample("Add a new item", true, strs("$fruit"), strs(cuckooSetup), "CF.ADD $fruit apple"),
			demoExample("Adding an item again stores it twice", true, strs("$fruit"), strs(cuckooSetup, "CF.ADD $fruit apple"), "CF.ADD $fruit apple", "CF.COUNT $fruit apple")),
		demoEntry("CF.ADDNX", cf, "Add an item only if the filter does not seem to hold it", "CF.ADDNX key item",
			demoExample("Add a new item", true, strs("$fruit"), strs(cuckooSetup), "CF.ADDNX $fruit apple"),
			demoExample("An item already there returns 0", false, strs("$fruit"), strs(cuckooSetup, "CF.ADD $fruit apple"), "CF.ADDNX $fruit apple")),
		demoEntry("CF.INSERT", cf, "Add several items, creating the filter with a given capacity if needed", "CF.INSERT key [CAPACITY capacity] [NOCREATE] ITEMS item [item ...]",
			demoExample("Create with a capacity and add", true, strs("$fruit"), nil, "CF.INSERT $fruit CAPACITY 500 ITEMS apple banana"),
			demoExample("NOCREATE on a missing key is an error", false, strs("$fruit"), nil, "CF.INSERT $fruit NOCREATE ITEMS apple")),
		demoEntry("CF.INSERTNX", cf, "Add the items the filter does not seem to hold yet", "CF.INSERTNX key [CAPACITY capacity] [NOCREATE] ITEMS item [item ...]",
			demoExample("Only the new item is added", true, strs("$fruit"), strs(cuckooSetup, "CF.ADD $fruit apple"), "CF.INSERTNX $fruit ITEMS apple kiwi")),
		demoEntry("CF.EXISTS", cf, "Tell whether an item may be in the filter (no false negatives)", "CF.EXISTS key item",
			demoExample("One item is there, one is not", false, strs("$fruit"), filled, "CF.EXISTS $fruit apple", "CF.EXISTS $fruit mango")),
		demoEntry("CF.MEXISTS", cf, "Tell, for several items, whether each may be in the filter", "CF.MEXISTS key item [item ...]",
			demoExample("Check three items at once", false, strs("$fruit"), filled, "CF.MEXISTS $fruit apple mango cherry")),
		demoEntry("CF.COUNT", cf, "Estimate how many times an item was added", "CF.COUNT key item",
			demoExample("An item added twice", false, strs("$fruit"), strs(cuckooSetup, "CF.INSERT $fruit ITEMS apple apple banana"), "CF.COUNT $fruit apple")),
		demoEntry("CF.DEL", cf, "Delete one occurrence of an item", "CF.DEL key item",
			demoExample("Delete an item", true, strs("$fruit"), filled, "CF.DEL $fruit apple", "CF.EXISTS $fruit apple"),
			demoExample("Deleting from a missing key is an error", false, strs("$fruit"), nil, "CF.DEL $fruit apple")),
		demoEntry("CF.COMPACT", cf, "Move items into older sub-filters and free the empty ones", "CF.COMPACT key",
			demoExample("A filter with one sub-filter has nothing to free", false, strs("$fruit"), filled, "CF.COMPACT $fruit")),
		demoEntry("CF.INFO", cf, "Return the size, bucket and item counts and settings of a filter", "CF.INFO key",
			demoExample("Every property", false, strs("$fruit"), filled, "CF.INFO $fruit")),
		demoEntry("CF.DEBUG", cf, "Show the internal figures of a filter on one line", "CF.DEBUG key",
			demoExample("Inspect a filter that has grown", false, strs("$fruit"), strs("CF.RESERVE $fruit 4", "CF.INSERT $fruit ITEMS a b c d e f g h"), "CF.DEBUG $fruit")),
		demoEntry("CF.SCANDUMP", cf, "Read a filter in chunks, for saving it elsewhere", "CF.SCANDUMP key iterator",
			demoExample("Iterator 0 returns the header", false, strs("$fruit"), filled, "CF.SCANDUMP $fruit 0"),
			demoExample("The next iterator returns the first chunk", false, strs("$fruit"), filled, "CF.SCANDUMP $fruit 1")),
		demoEntry("CF.LOADCHUNK", cf, "Restore a filter from the chunks CF.SCANDUMP returned", "CF.LOADCHUNK key iterator data",
			demoExample("Load the header, then the chunk", true, strs("$copy"), nil, hdr, chunk, "CF.EXISTS $copy apple")),
	)
}
