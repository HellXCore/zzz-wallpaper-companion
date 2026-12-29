package companion

import (
	"strings"
	"testing"
)

func TestDetectShimVersion(t *testing.T) {
	cases := []struct {
		name string
		html string
		want int
	}{
		{"pristine", "<html><head></head><body>tv</body></html>", 0},
		{"legacy v1", "<!--zzz-companion-media-fix-->\n<script>old()</script>", 1},
		{"legacy whitespace", "<!--  zzz-companion-media-fix  -->\n<script>old()</script>", 1},
		{"old version", "<!--zzz-companion-media-fix:v3-->\n<script>old()</script>", 3},
		{"current", patchStartMarker + "\n<script>new()</script>", patchVersion},
	}
	for _, c := range cases {
		if got := detectShimVersion(c.html); got != c.want {
			t.Errorf("%s: detectShimVersion = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestInjectShimUpgradesInPlace(t *testing.T) {
	old := "<html><head>\n<!--zzz-companion-media-fix:v2-->\n<script>old()</script>\n<title>TV</title></head></html>"
	out := injectShim(old)
	if got := detectShimVersion(out); got != patchVersion {
		t.Fatalf("version after upgrade = %d, want %d", got, patchVersion)
	}
	if n := len(shimBlockRe.FindAllString(out, -1)); n != 1 {
		t.Fatalf("shim blocks after upgrade = %d, want 1", n)
	}
	if !strings.Contains(out, "<title>TV</title>") {
		t.Fatal("upgrade lost surrounding markup")
	}
}
