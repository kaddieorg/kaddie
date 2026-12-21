package result_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kaddieorg/kaddie/pkg/tools/result"
)

func TestTruncateLeavesAResultUnderTheCapAlone(t *testing.T) {
	for _, in := range []string{"", "x", strings.Repeat("é", 10)} {
		if out, omitted := result.Truncate(in, 20); out != in || omitted != 0 {
			t.Errorf("Truncate(%q, 20) = %q, %d", in, out, omitted)
		}
	}
}

func TestTruncateMarkerAndUTF8Boundary(t *testing.T) {
	const max = 1000
	in := strings.Repeat("é", 5000) // 10000 bytes
	out, omitted := result.Truncate(in, max)
	if len(out) > max {
		t.Fatalf("len = %d, over %d", len(out), max)
	}
	i := strings.LastIndex(out, "\n[kaddie-tools: result truncated, ")
	if i < 0 {
		t.Fatalf("no marker line: %q", out[len(out)-200:])
	}
	kept, marker := out[:i], out[i+1:]
	if !utf8.ValidString(kept) || len(kept)%2 != 0 {
		t.Errorf("the cut is not on a character boundary (len %d)", len(kept))
	}
	want := fmt.Sprintf("[kaddie-tools: result truncated, %d of 10000 bytes omitted. Narrow the query (shorter range, more filters, a limit) to see the rest.]", omitted)
	if marker != want {
		t.Errorf("marker = %q\nwant     %q", marker, want)
	}
	if omitted != 10000-len(kept) {
		t.Errorf("omitted %d, kept %d", omitted, len(kept))
	}
}

func TestTruncateWithNoRoomForContentStillEndsInTheMarker(t *testing.T) {
	out, omitted := result.Truncate(strings.Repeat("a", 500), 10)
	if omitted != 500 || !strings.HasPrefix(out, "\n[kaddie-tools: result truncated, 500 of 500 bytes omitted.") {
		t.Errorf("out = %q, omitted %d", out, omitted)
	}
}
