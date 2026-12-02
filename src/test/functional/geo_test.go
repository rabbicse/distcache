// Functional scenario: store locator. GEOADD, GEOSEARCH by radius and box,
// GEODIST and GEOPOS using the classic Sicily example data.
package functional_test

import "testing"

func TestGeo_NearbyStores(t *testing.T) {
	c, _ := newClient(t)
	expect(t, c, ":2", "GEOADD", "stores", "13.361389", "38.115556", "Palermo", "15.087269", "37.502669", "Catania")
	expect(t, c, ":0", "GEOADD", "stores", "13.361389", "38.115556", "Palermo")
	expect(t, c, ":1", "GEOADD", "stores", "13.583333", "37.316667", "Agrigento")

	expect(t, c, `"166.2742"`, "GEODIST", "stores", "Palermo", "Catania", "km")
	expect(t, c, `"166274.1516"`, "GEODIST", "stores", "Palermo", "Catania")
	expect(t, c, "(nil)", "GEODIST", "stores", "Palermo", "Nowhere")

	// From a point near Catania: ascending by distance.
	expect(t, c, `*["Catania"]`,
		"GEOSEARCH", "stores", "FROMLONLAT", "15", "37", "BYRADIUS", "100", "km", "ASC")
	expect(t, c, `*["Catania", "Agrigento", "Palermo"]`,
		"GEOSEARCH", "stores", "FROMLONLAT", "15", "37", "BYRADIUS", "200", "km", "ASC")
	expect(t, c, `*["Palermo", "Agrigento", "Catania"]`,
		"GEOSEARCH", "stores", "FROMLONLAT", "15", "37", "BYRADIUS", "200", "km", "DESC")
	expect(t, c, `*["Catania"]`,
		"GEOSEARCH", "stores", "FROMLONLAT", "15", "37", "BYRADIUS", "200", "km", "ASC", "COUNT", "1")
	expect(t, c, `*[*["Catania", "56.4413"]]`,
		"GEOSEARCH", "stores", "FROMLONLAT", "15", "37", "BYRADIUS", "56.5", "km", "WITHDIST")
	// Search around an existing member, and in a box.
	expect(t, c, `*["Palermo", "Agrigento"]`,
		"GEOSEARCH", "stores", "FROMMEMBER", "Palermo", "BYRADIUS", "130", "km", "ASC")
	expect(t, c, `*["Palermo"]`,
		"GEOSEARCH", "stores", "FROMLONLAT", "13.36", "38.11", "BYBOX", "50", "50", "km")
	// GEOSEARCHSTORE materialises a result as a sorted set.
	expect(t, c, ":2", "GEOSEARCHSTORE", "near", "stores", "FROMLONLAT", "15", "37", "BYRADIUS", "150", "km")
	expect(t, c, ":2", "ZCARD", "near")
	if got := join(strs(t, c, "GEOSEARCH", "near", "FROMLONLAT", "15", "37", "BYRADIUS", "150", "km", "ASC")); got != "Catania,Agrigento" {
		t.Fatalf("search on stored set = %s", got)
	}
	// GEOPOS round-trips coordinates (to the 52-bit geohash precision).
	v, err := c.Do("GEOPOS", "stores", "Palermo", "ghost")
	if err != nil || len(v.Elems) != 2 || !v.Elems[1].Null && len(v.Elems[1].Elems) != 0 {
		t.Fatalf("GEOPOS = %v err %v", v, err)
	}
	if lon := string(v.Elems[0].Elems[0].Str); lon[:7] != "13.3613" {
		t.Fatalf("Palermo lon = %s", lon)
	}
}
