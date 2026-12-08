// Catalogue entries for the Bloom filter commands (BF.*). Every entry is a
// demo on a small filter of fruit names; the watched key is shown through
// BF.INFO, so a demo that adds items shows the count and size changing.

package web

import (
	"strconv"

	"github.com/rabbicse/distcache/src/internal/ds/bloom"
)

// fruitSetup reserves a small filter and adds three items to it.
const fruitSetup = "BF.RESERVE $fruit 0.01 100"

// fruitAdd adds three items to the filter fruitSetup reserves.
const fruitAdd = "BF.MADD $fruit apple banana cherry"

// bloomDump returns BF.LOADCHUNK lines that rebuild a 10-item filter holding
// "apple" into key: the SCANDUMP header at iterator 1, then the one bit-array
// chunk at the iterator SCANDUMP returned with it. The bytes are built here
// rather than written out, so they always match the server's format.
func bloomDump(key string) (header, chunk string) {
	f, err := bloom.New(10, 0.01, bloom.OptNoRound|bloom.OptForce64, 2)
	if err != nil {
		panic("explore: bloom demo filter: " + err.Error())
	}
	if _, err := f.Add([]byte("apple")); err != nil {
		panic("explore: bloom demo filter: " + err.Error())
	}
	next, data := f.Chunk(1, bloom.MaxChunk)
	header = "BF.LOADCHUNK " + key + " 1 " + quoteArg(string(f.AppendHeader(nil)))
	chunk = "BF.LOADCHUNK " + key + " " + strconv.FormatInt(next, 10) + " " + quoteArg(string(data))
	return header, chunk
}

func init() {
	const bf = "bloom"
	hdr, chunk := bloomDump("$copy")
	registerOps(
		demoEntry("BF.RESERVE", bf, "Create an empty Bloom filter with a chosen error rate and capacity", "BF.RESERVE key error_rate capacity [EXPANSION expansion] [NONSCALING]",
			demoExample("Reserve a filter for 1000 items at 1% error", true, strs("$fruit"), nil, "BF.RESERVE $fruit 0.01 1000"),
			demoExample("A non-scaling filter refuses items once full", true, strs("$fruit"), nil, "BF.RESERVE $fruit 0.01 2 NONSCALING", "BF.MADD $fruit apple banana cherry"),
			demoExample("Reserving an existing key is an error", false, strs("$fruit"), strs(fruitSetup), "BF.RESERVE $fruit 0.01 100")),
		demoEntry("BF.ADD", bf, "Add an item to a Bloom filter, creating the filter if needed", "BF.ADD key item",
			demoExample("Add a new item", true, strs("$fruit"), strs(fruitSetup), "BF.ADD $fruit apple"),
			demoExample("Adding an item again returns 0", false, strs("$fruit"), strs(fruitSetup, "BF.ADD $fruit apple"), "BF.ADD $fruit apple")),
		demoEntry("BF.MADD", bf, "Add several items to a Bloom filter at once", "BF.MADD key item [item ...]",
			demoExample("Add three items", true, strs("$fruit"), strs(fruitSetup), fruitAdd),
			demoExample("Items already there return 0", true, strs("$fruit"), strs(fruitSetup, "BF.ADD $fruit apple"), "BF.MADD $fruit apple kiwi")),
		demoEntry("BF.INSERT", bf, "Add items, creating the filter with the given options if needed", "BF.INSERT key [CAPACITY capacity] [ERROR error] [EXPANSION expansion] [NOCREATE] [NONSCALING] ITEMS item [item ...]",
			demoExample("Create with options and add", true, strs("$fruit"), nil, "BF.INSERT $fruit CAPACITY 500 ERROR 0.001 ITEMS apple banana"),
			demoExample("NOCREATE on a missing key is an error", false, strs("$fruit"), nil, "BF.INSERT $fruit NOCREATE ITEMS apple")),
		demoEntry("BF.EXISTS", bf, "Tell whether an item may have been added (no false negatives)", "BF.EXISTS key item",
			demoExample("One item is there, one is not", false, strs("$fruit"), strs(fruitSetup, fruitAdd), "BF.EXISTS $fruit apple", "BF.EXISTS $fruit mango")),
		demoEntry("BF.MEXISTS", bf, "Tell, for several items, whether each may have been added", "BF.MEXISTS key item [item ...]",
			demoExample("Check three items at once", false, strs("$fruit"), strs(fruitSetup, fruitAdd), "BF.MEXISTS $fruit apple mango cherry")),
		demoEntry("BF.INFO", bf, "Return the capacity, size, filter count, item count and expansion of a filter", "BF.INFO key [CAPACITY | SIZE | FILTERS | ITEMS | EXPANSION]",
			demoExample("Every property", false, strs("$fruit"), strs(fruitSetup, fruitAdd), "BF.INFO $fruit"),
			demoExample("One property", false, strs("$fruit"), strs(fruitSetup, fruitAdd), "BF.INFO $fruit ITEMS")),
		demoEntry("BF.CARD", bf, "Return the number of items added to a filter", "BF.CARD key",
			demoExample("Count the items", false, strs("$fruit"), strs(fruitSetup, fruitAdd), "BF.CARD $fruit"),
			demoExample("A missing key counts 0", false, strs("$fruit"), nil, "BF.CARD $fruit")),
		demoEntry("BF.DEBUG", bf, "Show the size and fill of each sub-filter of a Bloom filter", "BF.DEBUG key",
			demoExample("Inspect a filter that has grown", false, strs("$fruit"), strs("BF.RESERVE $fruit 0.01 2", fruitAdd), "BF.DEBUG $fruit")),
		demoEntry("BF.SCANDUMP", bf, "Read a filter in chunks, for saving it elsewhere", "BF.SCANDUMP key iterator",
			demoExample("Iterator 0 returns the header", false, strs("$fruit"), strs(fruitSetup, fruitAdd), "BF.SCANDUMP $fruit 0"),
			demoExample("The next iterator returns the bit-array chunk", false, strs("$fruit"), strs(fruitSetup, fruitAdd), "BF.SCANDUMP $fruit 1")),
		demoEntry("BF.LOADCHUNK", bf, "Restore a filter from the chunks BF.SCANDUMP returned", "BF.LOADCHUNK key iterator data",
			demoExample("Load the header, then the chunk", true, strs("$copy"), nil, hdr, chunk, "BF.EXISTS $copy apple")),
	)
}
