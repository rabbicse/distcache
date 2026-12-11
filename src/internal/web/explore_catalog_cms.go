// Catalogue entries for the Count-min sketch commands (CMS.*). The watched
// sketch is shown through CMS.INFO, so a demo that counts items shows the
// total changing.

package web

// cmsSetup creates a small sketch.
const cmsSetup = "CMS.INITBYDIM $hits 1000 5"

// cmsCount counts three pages in the sketch cmsSetup creates.
const cmsCount = "CMS.INCRBY $hits home 12 about 3 pricing 7"

func init() {
	const f = "cms"
	registerOps(
		demoEntry("CMS.INITBYDIM", f, "Create a Count-min sketch with a chosen width and depth", "CMS.INITBYDIM key width depth",
			demoExample("Create a 1000 by 5 sketch", true, strs("$hits"), nil, cmsSetup),
			demoExample("Creating an existing key is an error", false, strs("$hits"), strs(cmsSetup), cmsSetup)),
		demoEntry("CMS.INITBYPROB", f, "Create a Count-min sketch sized for an error bound and probability", "CMS.INITBYPROB key error probability",
			demoExample("0.1% overestimation, 1% of the time at most", true, strs("$hits"), nil, "CMS.INITBYPROB $hits 0.001 0.01", "CMS.INFO $hits")),
		demoEntry("CMS.INCRBY", f, "Add to the counts of one or more items", "CMS.INCRBY key item increment [item increment ...]",
			demoExample("Count page views", true, strs("$hits"), strs(cmsSetup), cmsCount),
			demoExample("A missing sketch is an error", false, strs("$hits"), nil, "CMS.INCRBY $hits home 1")),
		demoEntry("CMS.QUERY", f, "Estimate the counts of one or more items", "CMS.QUERY key item [item ...]",
			demoExample("Counted and unseen items", false, strs("$hits"), strs(cmsSetup, cmsCount), "CMS.QUERY $hits home pricing missing")),
		demoEntry("CMS.MERGE", f, "Store the weighted sum of several sketches in another", "CMS.MERGE destination numKeys source [source ...] [WEIGHTS weight [weight ...]]",
			demoExample("Add two days together", true, strs("$week"), strs("CMS.INITBYDIM $mon 1000 5", "CMS.INITBYDIM $tue 1000 5", "CMS.INITBYDIM $week 1000 5", "CMS.INCRBY $mon home 5", "CMS.INCRBY $tue home 8"),
				"CMS.MERGE $week 2 $mon $tue", "CMS.QUERY $week home"),
			demoExample("Weigh one source double", true, strs("$week"), strs("CMS.INITBYDIM $mon 1000 5", "CMS.INITBYDIM $week 1000 5", "CMS.INCRBY $mon home 5"),
				"CMS.MERGE $week 1 $mon WEIGHTS 2", "CMS.QUERY $week home")),
		demoEntry("CMS.INFO", f, "Return the width, depth and total count of a sketch", "CMS.INFO key",
			demoExample("Inspect a sketch", false, strs("$hits"), strs(cmsSetup, cmsCount), "CMS.INFO $hits")),
	)
}
