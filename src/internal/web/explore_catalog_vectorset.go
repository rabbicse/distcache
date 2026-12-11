// Catalogue entries for the vector set commands (V*). Every entry is a demo
// on a small set of 2-D compass points, so similarities are easy to read;
// the watched key is shown through VINFO, so a demo that adds or removes
// elements shows the size changing.
//
// Redis gives the vector set commands no ACL category, so unlike the other
// module families this one is keyed by its module name, "vectorset" (the
// name COMMAND LIST FILTERBY MODULE takes).

package web

// Setup lines for the compass set: four points, two with attributes.
var compassSetup = strs(
	`VADD $pts VALUES 2 1 0 east NOQUANT SETATTR '{"deg":0,"name":"east"}'`,
	`VADD $pts VALUES 2 0 1 north NOQUANT SETATTR '{"deg":90,"name":"north"}'`,
	"VADD $pts VALUES 2 -1 0 west NOQUANT",
	"VADD $pts VALUES 2 0.7 0.7 northeast NOQUANT",
)

func init() {
	const vs = "vectorset"
	registerOps(
		demoEntry("VADD", vs, "Add an element with its vector to a vector set, or update the vector of an existing one", "VADD key [REDUCE dim] (FP32 vector | VALUES num value [value ...]) element [CAS] [NOQUANT | Q8 | BIN] [EF build-exploration-factor] [SETATTR attributes] [M numlinks]",
			demoExample("Add a 2-D point (8-bit quantization by default)", true, strs("$pts"), nil, "VADD $pts VALUES 2 1 0 east"),
			demoExample("Add with JSON attributes and full float precision", true, strs("$pts"), nil, `VADD $pts VALUES 2 0 1 north NOQUANT SETATTR '{"deg":90}'`),
			demoExample("A vector of another dimension is an error", false, strs("$pts"), compassSetup, "VADD $pts VALUES 3 1 0 0 up NOQUANT")),
		demoEntry("VREM", vs, "Remove an element from a vector set", "VREM key element",
			demoExample("Remove an element", true, strs("$pts"), compassSetup, "VREM $pts west"),
			demoExample("Removing a missing element returns 0", false, strs("$pts"), compassSetup, "VREM $pts south")),
		demoEntry("VSIM", vs, "Return the elements most similar to a vector or to an element", "VSIM key (ELE | FP32 | VALUES num) (vector | element) [WITHSCORES] [WITHATTRIBS] [COUNT num] [EPSILON delta] [EF search-exploration-factor] [FILTER expression] [FILTER-EF max-filtering-effort] [TRUTH] [NOTHREAD]",
			demoExample("Nearest to a vector, with similarity scores", false, strs("$pts"), compassSetup, "VSIM $pts VALUES 2 1 0.2 WITHSCORES"),
			demoExample("Nearest to an element, keeping only matching attributes", false, strs("$pts"), compassSetup, "VSIM $pts ELE east FILTER '.deg > 45' WITHATTRIBS"),
			demoExample("The two nearest by an exact linear scan", false, strs("$pts"), compassSetup, "VSIM $pts ELE north COUNT 2 TRUTH")),
		demoEntry("VDIM", vs, "Return the dimension of the vectors in a vector set", "VDIM key",
			demoExample("The dimension of the compass points", false, strs("$pts"), compassSetup, "VDIM $pts")),
		demoEntry("VCARD", vs, "Return the number of elements in a vector set", "VCARD key",
			demoExample("Count the elements", false, strs("$pts"), compassSetup, "VCARD $pts"),
			demoExample("A missing key counts 0", false, strs("$pts"), nil, "VCARD $pts")),
		demoEntry("VEMB", vs, "Return the vector of an element, as stored", "VEMB key element [RAW]",
			demoExample("The vector of an element", false, strs("$pts"), compassSetup, "VEMB $pts northeast"),
			demoExample("The raw stored form: quantization, bytes and norm", false, strs("$pts"), compassSetup, "VEMB $pts northeast RAW")),
		demoEntry("VLINKS", vs, "Return the neighbours of an element at each layer of the HNSW graph", "VLINKS key element [WITHSCORES]",
			demoExample("Neighbours with their similarity", false, strs("$pts"), compassSetup, "VLINKS $pts east WITHSCORES")),
		demoEntry("VINFO", vs, "Return the quantization, dimension, size and graph parameters of a vector set", "VINFO key",
			demoExample("Describe the set", false, strs("$pts"), compassSetup, "VINFO $pts")),
		demoEntry("VSETATTR", vs, "Set or remove the JSON attributes of an element", "VSETATTR key element json",
			demoExample("Attach attributes to an element", true, strs("$pts"), compassSetup, `VSETATTR $pts west '{"deg":180,"name":"west"}'`),
			demoExample("An empty string removes them", true, strs("$pts"), compassSetup, `VSETATTR $pts north ""`)),
		demoEntry("VGETATTR", vs, "Return the JSON attributes of an element", "VGETATTR key element",
			demoExample("Read the attributes", false, strs("$pts"), compassSetup, "VGETATTR $pts north"),
			demoExample("An element without attributes returns nil", false, strs("$pts"), compassSetup, "VGETATTR $pts west")),
		demoEntry("VRANDMEMBER", vs, "Return one or more random elements of a vector set", "VRANDMEMBER key [count]",
			demoExample("One random element", false, strs("$pts"), compassSetup, "VRANDMEMBER $pts"),
			demoExample("Three distinct elements", false, strs("$pts"), compassSetup, "VRANDMEMBER $pts 3"),
			demoExample("A negative count may repeat elements", false, strs("$pts"), compassSetup, "VRANDMEMBER $pts -6")),
		demoEntry("VISMEMBER", vs, "Tell whether an element is in a vector set", "VISMEMBER key element",
			demoExample("One element is there, one is not", false, strs("$pts"), compassSetup, "VISMEMBER $pts east", "VISMEMBER $pts south")),
		demoEntry("VRANGE", vs, "Return elements in byte order between two bounds", "VRANGE key start end [count]",
			demoExample("Every element in byte order", false, strs("$pts"), compassSetup, "VRANGE $pts - +"),
			demoExample("At most two elements after north", false, strs("$pts"), compassSetup, "VRANGE $pts (north + 2")),
	)
}
