// Catalogue entries for the t-digest commands (TDIGEST.*). Every entry is a
// demo on a small sketch of response times; the watched key is shown through
// TDIGEST.INFO, so a demo that adds observations shows the counts changing.

package web

// latencySetup creates a sketch of response times.
const latencySetup = "TDIGEST.CREATE $latency"

// latencyAdd adds ten observations to the sketch latencySetup creates.
const latencyAdd = "TDIGEST.ADD $latency 12 15 18 20 22 25 30 45 80 250"

func init() {
	const td = "tdigest"
	// filled is the setup of the query demos. The query at the end merges the
	// buffered observations, which the first query of a demo would otherwise
	// do, changing TDIGEST.INFO.
	filled := strs(latencySetup, latencyAdd, "TDIGEST.QUANTILE $latency 0.5")
	// other adds a second sketch for the merge demos.
	other := strs(latencySetup, latencyAdd, "TDIGEST.CREATE $other", "TDIGEST.ADD $other 5 8 400")
	// query builds a demo that only reads the filled sketch.
	query := func(title string, steps ...string) opExample {
		return demoExample(title, false, strs("$latency"), filled, steps...)
	}
	registerOps(
		demoEntry("TDIGEST.CREATE", td, "Create an empty t-digest sketch", "TDIGEST.CREATE key [COMPRESSION compression]",
			demoExample("Create with the default compression of 100", true, strs("$latency"), nil, latencySetup),
			demoExample("A higher compression is more accurate and uses more memory", true, strs("$latency"), nil, "TDIGEST.CREATE $latency COMPRESSION 500"),
			demoExample("Creating an existing key is an error", false, strs("$latency"), strs(latencySetup), latencySetup)),
		demoEntry("TDIGEST.ADD", td, "Add observations to a sketch", "TDIGEST.ADD key value [value ...]",
			demoExample("Add ten response times", true, strs("$latency"), strs(latencySetup), latencyAdd),
			demoExample("Infinite values are an error", false, strs("$latency"), strs(latencySetup), "TDIGEST.ADD $latency inf")),
		demoEntry("TDIGEST.RESET", td, "Remove every observation from a sketch", "TDIGEST.RESET key",
			demoExample("Empty a sketch", true, strs("$latency"), filled, "TDIGEST.RESET $latency")),
		demoEntry("TDIGEST.MERGE", td, "Merge several sketches into one", "TDIGEST.MERGE destination-key numkeys source-key [source-key ...] [COMPRESSION compression] [OVERRIDE]",
			demoExample("Merge two sketches into a new one", true, strs("$all"), other, "TDIGEST.MERGE $all 2 $latency $other", "TDIGEST.MAX $all"),
			demoExample("OVERRIDE replaces the destination", true, strs("$latency"), other, "TDIGEST.MERGE $latency 1 $other OVERRIDE", "TDIGEST.MAX $latency")),
		demoEntry("TDIGEST.MIN", td, "Return the smallest observation", "TDIGEST.MIN key",
			query("Fastest response", "TDIGEST.MIN $latency")),
		demoEntry("TDIGEST.MAX", td, "Return the largest observation", "TDIGEST.MAX key",
			query("Slowest response", "TDIGEST.MAX $latency")),
		demoEntry("TDIGEST.QUANTILE", td, "Estimate the value at each fraction of the observations", "TDIGEST.QUANTILE key quantile [quantile ...]",
			query("Median, 90th and 99th percentile", "TDIGEST.QUANTILE $latency 0.5 0.9 0.99")),
		demoEntry("TDIGEST.CDF", td, "Estimate the fraction of observations below each value", "TDIGEST.CDF key value [value ...]",
			query("Share of requests under 20 and 100 ms", "TDIGEST.CDF $latency 20 100")),
		demoEntry("TDIGEST.RANK", td, "Estimate how many observations are smaller than each value", "TDIGEST.RANK key value [value ...]",
			query("Ranks of three values", "TDIGEST.RANK $latency 1 22 1000")),
		demoEntry("TDIGEST.REVRANK", td, "Estimate how many observations are larger than each value", "TDIGEST.REVRANK key value [value ...]",
			query("Reverse ranks of three values", "TDIGEST.REVRANK $latency 1 22 1000")),
		demoEntry("TDIGEST.BYRANK", td, "Estimate the value at each rank, counted from the smallest", "TDIGEST.BYRANK key rank [rank ...]",
			query("The smallest, the sixth and one past the end", "TDIGEST.BYRANK $latency 0 5 10")),
		demoEntry("TDIGEST.BYREVRANK", td, "Estimate the value at each rank, counted from the largest", "TDIGEST.BYREVRANK key reverse_rank [reverse_rank ...]",
			query("The largest and the second largest", "TDIGEST.BYREVRANK $latency 0 1")),
		demoEntry("TDIGEST.TRIMMED_MEAN", td, "Estimate the mean without the lowest and highest observations", "TDIGEST.TRIMMED_MEAN key low_cut_quantile high_cut_quantile",
			query("Mean of the middle 80%", "TDIGEST.TRIMMED_MEAN $latency 0.1 0.9")),
		demoEntry("TDIGEST.INFO", td, "Return the settings and counters of a sketch", "TDIGEST.INFO key",
			query("Inspect a sketch", "TDIGEST.INFO $latency")),
	)
}
