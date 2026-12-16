package run

import "testing"

// TestRedisName checks that target labels name the Redis version from the
// image tag, and fall back to plain "Redis" when the tag says nothing.
func TestRedisName(t *testing.T) {
	cases := map[string]string{
		"redis:8.12.2":                     "Redis 8.12.2",
		"redis:8.4":                        "Redis 8.4",
		"redis":                            "Redis",
		"redis:latest":                     "Redis",
		"docker.io/library/redis:8.12.2":   "Redis 8.12.2",
		"localhost:5000/redis":             "Redis",
		"localhost:5000/redis:8.12":        "Redis 8.12",
		"redis:8.12.2@sha256:0123456789ab": "Redis 8.12.2",
		"redis@sha256:0123456789ab":        "Redis",
	}
	for image, want := range cases {
		if got := RedisName(image); got != want {
			t.Errorf("RedisName(%q) = %q, want %q", image, got, want)
		}
	}
}

// TestDefaultTargetsLabels checks that both Redis targets carry the image's
// version and DistCache keeps its plain label.
func TestDefaultTargetsLabels(t *testing.T) {
	got := DefaultTargets("redis:8.12.2")
	want := []string{"Redis 8.12.2 default", "Redis 8.12.2 --io-threads 4", "DistCache"}
	if len(got) != len(want) {
		t.Fatalf("%d targets, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Label != w {
			t.Errorf("target %d label %q, want %q", i, got[i].Label, w)
		}
	}
}

func TestLabelWithVersion(t *testing.T) {
	cases := []struct{ label, version, want string }{
		{"Redis 8.12.2 default", "8.12.2", "Redis 8.12.2 default"},
		{"Redis default", "8.12.2", "Redis default 8.12.2"},
		{"DistCache", "2.1.0", "DistCache 2.1.0"},
		{"DistCache", "", "DistCache"},
	}
	for _, c := range cases {
		if got := labelWithVersion(c.label, c.version); got != c.want {
			t.Errorf("labelWithVersion(%q, %q) = %q, want %q", c.label, c.version, got, c.want)
		}
	}
}
