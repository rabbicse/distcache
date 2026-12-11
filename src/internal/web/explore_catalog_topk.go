// Catalogue entries for the Top-K commands (TOPK.*). The watched key is shown
// through TOPK.INFO, which holds only the parameters, so only creating it
// counts as a change; the demos that add items show the list in their steps.

package web

// topKSetup reserves a Top-K of three songs.
const topKSetup = "TOPK.RESERVE $songs 3"

// topKPlays counts some plays in the sketch topKSetup reserves.
const topKPlays = "TOPK.INCRBY $songs help 9 yesterday 5 something 3"

func init() {
	const f = "topk"
	registerOps(
		demoEntry("TOPK.RESERVE", f, "Create a Top-K that keeps the k most frequent items", "TOPK.RESERVE key topk [width depth decay]",
			demoExample("Keep the top 3", true, strs("$songs"), nil, topKSetup),
			demoExample("Choose the sketch size and decay", true, strs("$songs"), nil, "TOPK.RESERVE $songs 10 50 5 0.9"),
			demoExample("Reserving an existing key is an error", false, strs("$songs"), strs(topKSetup), topKSetup)),
		demoEntry("TOPK.ADD", f, "Count items once each; returns the item each one pushed out of the list", "TOPK.ADD key items [items ...]",
			demoExample("Add some plays", false, strs("$songs"), strs(topKSetup), "TOPK.ADD $songs help help yesterday", "TOPK.LIST $songs WITHCOUNT")),
		demoEntry("TOPK.INCRBY", f, "Count items several times at once", "TOPK.INCRBY key item increment [item increment ...]",
			demoExample("A fourth song pushes the least played out", false, strs("$songs"), strs(topKSetup, topKPlays), "TOPK.INCRBY $songs imagine 20", "TOPK.LIST $songs")),
		demoEntry("TOPK.QUERY", f, "Tell, for several items, whether each is in the top list", "TOPK.QUERY key item [item ...]",
			demoExample("One is listed, one is not", false, strs("$songs"), strs(topKSetup, topKPlays), "TOPK.QUERY $songs help missing")),
		demoEntry("TOPK.COUNT", f, "Estimate the counts of items (deprecated in RedisBloom)", "TOPK.COUNT key item [item ...]",
			demoExample("Estimated play counts", false, strs("$songs"), strs(topKSetup, topKPlays), "TOPK.COUNT $songs help yesterday missing")),
		demoEntry("TOPK.LIST", f, "List the top items, most frequent first", "TOPK.LIST key [WITHCOUNT]",
			demoExample("The list", false, strs("$songs"), strs(topKSetup, topKPlays), "TOPK.LIST $songs"),
			demoExample("With counts", false, strs("$songs"), strs(topKSetup, topKPlays), "TOPK.LIST $songs WITHCOUNT")),
		demoEntry("TOPK.INFO", f, "Return the k, width, depth and decay of a Top-K", "TOPK.INFO key",
			demoExample("Inspect the parameters", false, strs("$songs"), strs(topKSetup), "TOPK.INFO $songs")),
	)
}
